package persona.core.designsystem

import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.xmlpull.v1.XmlPullParser
import persona.core.contracts.BuiltinDrivers
import persona.core.contracts.DriverBrandWire
import persona.core.contracts.DriverDescriptorWire
import persona.core.contracts.DriverFamily
import persona.core.contracts.DriverIconKind
import persona.core.contracts.DriverIconWire
import persona.core.contracts.Session

/** Which mark an agent's row draws and whether it carries the command line's </> badge (#6390), as iOS and the web. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh")
class AgentMarkTest {
    @get:Rule val rule = createComposeRule()

    private fun session(
        agent: String? = null,
        surface: String? = null,
        source: String? = null,
        assistant: Boolean = false,
        label: String? = null,
        model: String? = null,
        host: String? = null,
        spaceKind: String? = null,
        paneId: String? = null,
        launcher: String? = null,
        sourceInstanceId: String? = null,
    ) = Session(
        sessionId = "s",
        agent = agent,
        agentSurface = surface,
        sourceKind = source,
        assistant = assistant,
        agentLabelHint = label,
        model = model,
        host = host,
        spaceKind = spaceKind,
        paneId = paneId,
        launcher = launcher,
        sourceInstanceId = sourceInstanceId,
    )

    @Test fun claudeAndAnOlderHubAreClaude() {
        for (agent in listOf(null, "", "claude")) assertEquals(AgentMarkKind.Claude, session(agent).agentMark?.kind)
    }

    @Test fun codexFromATerminalOrItsAppIsCodex() {
        assertEquals(AgentMarkKind.Codex, session("codex").agentMark?.kind)
        assertEquals(AgentMarkKind.Codex, session("claude", source = "codex_history").agentMark?.kind)
        assertEquals(AgentMarkKind.Codex, session(source = "codex_app_server").agentMark?.kind)
    }

    @Test fun traeHasItsMarkAndOthersTheirLetter() {
        assertEquals(AgentMarkKind.Trae, session("trae").agentMark?.kind)
        assertEquals(AgentMarkSpec(AgentMarkKind.Trae, "TRAE CLI", null), session("trae-cli").agentMark)
        val traex = session("traex").agentMark!!
        assertEquals(AgentMarkKind.Trae, traex.kind)
        assertEquals("TRAE CLI", traex.name)
        assertEquals(AgentMarkSpec(AgentMarkKind.Trae, "TRAE CLI", null), session("traecli").agentMark)
        assertEquals(AgentMarkKind.Dsh, session("dsh", label = "DSH").agentMark?.kind)
    }

    /**
     * #8143: Paseo calls every provider but Claude Code and Codex "paseo"; one whose launcher or label names a mark the
     * design system has draws it, any other its own name's letter, never the engine's.
     */
    @Test fun aPaseoProviderTakesTheMarkItsLauncherOrLabelNames() {
        fun paseo(label: String?, launcher: String?) =
            Session(sessionId = "paseo-1", agent = "paseo", agentLabelHint = label, launcher = launcher, sourceKind = "runtime").agentMark!!
        assertEquals(AgentMarkSpec(AgentMarkKind.Trae, "TRAE CLI", null), paseo("TRAE CLI", "traecli"))
        assertEquals(AgentMarkKind.Trae, paseo(null, "traecli").kind)
        assertEquals(AgentMarkKind.Trae, paseo("Trae Agent", "my-agent").kind)
        assertEquals(AgentMarkKind.Claude, paseo("Claude Code (ACP)", "claude-acp").kind)
        val grok = paseo("My Grok", "grok")
        assertEquals(AgentMarkKind.Grok, grok.kind)
        assertEquals("My Grok", grok.name)
        assertEquals("grok", paseo("Paseo", "grok").name)
        // Its Claude Code and Codex providers are those agents'.
        assertEquals(AgentMarkKind.Claude, Session(sessionId = "s", agent = "claude", launcher = "my-claude", sourceKind = "runtime").agentMark?.kind)
        assertEquals(AgentMarkKind.Codex, Session(sessionId = "s", agent = "codex", launcher = "my-codex", sourceKind = "runtime").agentMark?.kind)
    }

    @Test fun knownMarksGoByTheFirstWordOfAnyName() {
        assertEquals(listOf(AgentMarkKind.Claude, AgentMarkKind.Claude, AgentMarkKind.Codex, AgentMarkKind.Trae, AgentMarkKind.Trae, AgentMarkKind.Trae, AgentMarkKind.Trae),
            listOf("claude", "Claude-Code", "codex", "traex", "TRAE CLI", "trae_cli", " traecli ").map(::knownAgentMark))
        assertEquals(listOf(null, null, null, null),
            listOf(null, "", "unknown harness", "-trae").map(::knownAgentMark))
        assertEquals(listOf(AgentMarkKind.Grok, AgentMarkKind.Grok, AgentMarkKind.Antigravity, AgentMarkKind.Kimi, AgentMarkKind.Copilot),
            listOf("Grok · Official", "Grok Build", "Google Antigravity", "Kimi CLI", "GitHub Copilot CLI").map(::knownAgentMark))
        assertEquals(AgentMarkKind.OpenCode, session("opencode").agentMark?.kind)
        assertEquals(AgentMarkKind.Pi, session("pi", label = "My pi profile").agentMark?.kind)
        assertEquals(AgentMarkKind.Antigravity, Session(sessionId = "s", agent = "agy", launcher = "my-remote-launcher").agentMark?.kind)
        assertEquals(AgentMarkKind.Grok, Session(sessionId = "s", agent = "grok", launcher = "claude").agentMark?.kind)
    }

    @Test fun decorativeInitialFitsTheSameTileAtMaximumTextSize() {
        val fontScale = mutableFloatStateOf(1f)
        rule.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale.floatValue)) {
                PersonaTheme { JAgentMark(AgentMarkSpec(null, "studio-runtime", null)) }
            }
        }
        fun initialWidth(): Float {
            val result = mutableListOf<TextLayoutResult>()
            val node = rule.onNodeWithText("S", useUnmergedTree = true).fetchSemanticsNode()
            val _ = node.config[SemanticsActions.GetTextLayoutResult].action!!.invoke(result)
            return result.single().getBoundingBox(0).width
        }
        val normal = initialWidth()
        rule.runOnIdle { fontScale.floatValue = 2f }
        assertEquals(normal, initialWidth(), 1f)
    }

    @Test fun theClientComesFromAgentSurface() {
        assertEquals(AgentSurface.Cli, session("claude", "cli").agentMark?.surface)
        assertEquals(AgentSurface.Desktop, session("codex", "desktop").agentMark?.surface)
        assertNull(session("codex", "sdk").agentMark?.surface)
        assertNull(session("codex").agentMark?.surface)
    }

    @Test fun personasOwnConversationsHaveNone() {
        assertNull(session(assistant = true).agentMark)
    }

    @Test fun theMarkSaysTheAgentAndItsClient() {
        rule.setContent {
            Column {
                for (style in AppStyle.entries) PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                    JAgentMark(AgentMarkSpec(AgentMarkKind.Claude, "Claude Code", AgentSurface.Cli), Modifier.testTag("cli-$style"))
                    JAgentMark(AgentMarkSpec(AgentMarkKind.Codex, "Codex", AgentSurface.Desktop), Modifier.testTag("desktop-$style"))
                    JAgentMark(AgentMarkSpec(null, "amp", null), Modifier.testTag("letter-$style"))
                }
            }
        }
        // Each style draws one of each: the three styles say the same.
        for ((said, n) in listOf("Claude Code（命令行版）" to 3, "Codex（桌面版）" to 3, "amp" to 3)) {
            rule.onAllNodesWithContentDescription(said, useUnmergedTree = true).assertCountEquals(n)
        }
    }

    @Test fun knownAgentsKeepTheirOwnMarkAcrossModelSwitchesAndOnlyUnknownFallsBackToModel() {
        val proxiedClaude = session(agent = "claude", model = "deepseek-r1").agentMark!!
        assertEquals(AgentMarkKind.Claude, proxiedClaude.kind)
        assertEquals("Claude Code", proxiedClaude.name)

        val proxiedCodex = session(agent = "codex", model = "deepseek-r1").agentMark!!
        assertEquals(AgentMarkKind.Codex, proxiedCodex.kind)
        assertEquals("Codex", proxiedCodex.name)

        val customWithModel = session(agent = "my-cli", label = "My CLI", model = "kimi-k2").agentMark!!
        assertEquals(AgentMarkKind.Kimi, customWithModel.kind)
        assertEquals("Kimi", customWithModel.name)

        val paseoModel = session(agent = "paseo", model = "gpt-5.4", host = "paseo").agentMark!!
        assertEquals(AgentMarkKind.Codex, paseoModel.kind)
        assertEquals("OpenAI", paseoModel.name)
    }

    @Test fun coloredBrandsDisableMonochromeTintAndHostingEnginesResolveAcrossSources() {
        val colored = setOf(AgentMarkKind.Claude, AgentMarkKind.Trae, AgentMarkKind.Gemini, AgentMarkKind.Antigravity, AgentMarkKind.Dsh)
        for (kind in AgentMarkKind.entries) {
            assertEquals(kind !in colored, kind.tinted)
        }
        for (known in KnownHostingEngine.entries) {
            assertEquals(HostingEngine.Known(known), HostingEngine.of(session(host = known.id)))
        }
        assertEquals(HostingEngine.Known(KnownHostingEngine.Orca), HostingEngine.of(session(spaceKind = "orca")))
        assertEquals(HostingEngine.Known(KnownHostingEngine.Orca), HostingEngine.of(session(paneId = "orca:w1:p2")))
        assertEquals(HostingEngine.Known(KnownHostingEngine.Herdr), HostingEngine.of(session(paneId = "w9:p1")))
        assertEquals(HostingEngine.Known(KnownHostingEngine.HerdrCore), HostingEngine.of(session(paneId = "herdr-core:t1")))
        assertEquals(HostingEngine.Known(KnownHostingEngine.Orca), HostingEngine.of(session(source = "runtime", sourceInstanceId = "orca")))
        assertEquals(HostingEngine.Custom("nebula"), HostingEngine.of(session(host = "nebula")))
        assertNull(HostingEngine.of(session(spaceKind = "codex_app")))

        val hosted = session(agent = "claude", host = "orca").agentMark!!
        assertEquals(HostingEngine.Known(KnownHostingEngine.Orca), hosted.hostingEngine)
        rule.setContent {
            PersonaTheme { JAgentMark(hosted, size = Tokens.Size.wellXS, showEngineBadge = true) }
        }
        rule.onAllNodesWithContentDescription("Claude Code · Orca", useUnmergedTree = true).assertCountEquals(1)
    }

    @Test fun inlineAgentMarkSuppressesEngineBadgeUnlessRequested() {
        val hosted = session(agent = "claude", host = "orca").agentMark!!
        rule.setContent {
            PersonaTheme { JAgentMark(hosted) }
        }
        rule.onAllNodesWithContentDescription("Claude Code", useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodesWithContentDescription("Claude Code · Orca", useUnmergedTree = true).assertCountEquals(0)
    }

    @Test fun agentIconBackdropAndBadgePreferencesPersistCleanlyInAppStyleStore() {
        val context = androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>()
        val store = AppStyleStore(context)
        assertEquals(AgentIconBackdrop.None, store.agentIconBackdrop.value)
        assertEquals(true, store.agentEngineBadge.value)

        store.setAgentIconBackdrop(AgentIconBackdrop.Circle)
        store.setAgentEngineBadge(false)
        assertEquals(AgentIconBackdrop.Circle, store.agentIconBackdrop.value)
        assertEquals(false, store.agentEngineBadge.value)

        val reloaded = AppStyleStore(context)
        assertEquals(AgentIconBackdrop.Circle, reloaded.agentIconBackdrop.value)
        assertEquals(false, reloaded.agentEngineBadge.value)

        reloaded.setAgentIconBackdrop(AgentIconBackdrop.None)
        reloaded.setAgentEngineBadge(true)
        assertEquals(AgentIconBackdrop.None, AppStyleStore(context).agentIconBackdrop.value)
        assertEquals(true, AppStyleStore(context).agentEngineBadge.value)
    }

    @Test fun engineBadgeScalesProportionallyWithMinAndMaxBounds() {
        assertEquals(8.dp, engineBadgeSize(16.dp))
        assertEquals(26.dp * 0.48f, engineBadgeSize(26.dp))
        assertEquals(16.dp, engineBadgeSize(40.dp))

        val hosted = session(agent = "claude", host = "orca").agentMark!!
        rule.setContent {
            PersonaTheme { JAgentMark(hosted, size = Tokens.Size.icon + Tokens.Space.Standard.xxs, showEngineBadge = true) }
        }
        rule.onAllNodesWithContentDescription("Claude Code · Orca", useUnmergedTree = true).assertCountEquals(1)
    }

    @Test fun antigravityDesktopKeepsOwnMarkAcrossGeminiModel() {
        assertEquals(AgentMarkKind.Antigravity, knownAgentMark("antigravity-desktop"))
        assertEquals(AgentMarkKind.Antigravity, knownAgentMark("Antigravity Desktop"))

        val labeled = session(agent = "antigravity-desktop", label = "Antigravity Desktop", model = "gemini-4-neon-xhigh").agentMark!!
        assertEquals(AgentMarkKind.Antigravity, labeled.kind)
        assertEquals("Antigravity Desktop", labeled.name)

        val unlabeled = session(agent = "antigravity-desktop", model = "gemini-4-neon-xhigh").agentMark!!
        assertEquals(AgentMarkKind.Antigravity, unlabeled.kind)
        assertEquals("antigravity-desktop", unlabeled.name)
    }

    @Test fun allBrandAndEngineVectorDrawablesUseAndroidSafeArcSyntax() {
        val context = androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>()
        val resources = context.resources
        val androidNs = "http://schemas.android.com/apk/res/android"
        val expectedArity = mapOf('m' to 2, 'l' to 2, 'h' to 1, 'v' to 1, 'c' to 6, 's' to 4, 'q' to 4, 't' to 2, 'a' to 7, 'z' to 0)
        val cmdRegex = Regex("[A-Za-z][^A-Za-z]*")
        val floatRegex = Regex("""-?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?""")
        val resIds = buildSet {
            for (kind in AgentMarkKind.entries) {
                add(kind.drawable)
                add(kind.darkDrawable)
            }
            for (engine in KnownHostingEngine.entries) {
                add(engine.lightDrawable)
                add(engine.darkDrawable)
            }
        }
        for (resId in resIds) {
            val resName = resources.getResourceEntryName(resId)
            var pathCount = 0
            resources.getXml(resId).use { parser ->
                while (parser.eventType != XmlPullParser.END_DOCUMENT) {
                    if (parser.eventType == XmlPullParser.START_TAG && parser.name == "path") {
                        val pathData = parser.getAttributeValue(androidNs, "pathData")
                        assertTrue("$resName path missing android:pathData", !pathData.isNullOrBlank())
                        pathCount++
                        val nodes = PathParser().parsePathString(pathData!!).toNodes()
                        assertTrue("$resName failed Compose PathParser", nodes.isNotEmpty())
                        for (match in cmdRegex.findAll(pathData)) {
                            val segment = match.value
                            val op = segment[0].lowercaseChar()
                            val arity = expectedArity[op]
                            assertTrue("$resName unknown command '$op'", arity != null)
                            val nums = floatRegex.findAll(segment.substring(1)).map { it.value }.toList()
                            if (arity == 0) {
                                assertEquals("$resName command '$op' expected no args", 0, nums.size)
                            } else {
                                assertTrue("$resName command '$op' has invalid arg count ${nums.size}: $segment",
                                    nums.isNotEmpty() && nums.size % arity!! == 0)
                            }
                            if (op == 'a') {
                                for (i in nums.indices step 7) {
                                    assertTrue("$resName arc large-arc-flag must be '0' or '1' (got '${nums[i + 3]}')",
                                        nums[i + 3] == "0" || nums[i + 3] == "1")
                                    assertTrue("$resName arc sweep-flag must be '0' or '1' (got '${nums[i + 4]}')",
                                        nums[i + 4] == "0" || nums[i + 4] == "1")
                                }
                            }
                        }
                    }
                    parser.next()
                }
            }
            assertTrue("$resName had no <path> elements", pathCount > 0)
        }
    }

    @Test fun driverDescriptorControlsBrandMarkAndUnknownDegradesToLetterTile() {
        // Built-in descriptors map via their icon keys.
        assertEquals(AgentMarkSpec(AgentMarkKind.Claude, "Claude Code", null), session(agent = "claude").copy(driver = BuiltinDrivers.Claude).agentMark)
        assertEquals(AgentMarkSpec(AgentMarkKind.Codex, "Codex", null), session(agent = "codex").copy(driver = BuiltinDrivers.Codex).agentMark)
        assertEquals(AgentMarkSpec(AgentMarkKind.Antigravity, "Antigravity", null), session(agent = "agy").copy(driver = BuiltinDrivers.Agy).agentMark)
        assertEquals(AgentMarkSpec(AgentMarkKind.Trae, "TRAE CLI", null), session(agent = "traex").copy(driver = BuiltinDrivers.Traex).agentMark)

        // Unknown driver degrades to a letter-tile badge and never falls back to model vendor or Claude.
        val future = DriverDescriptorWire(
            family = DriverFamily.Unknown("future-driver"),
            displayName = "Quantum Agent",
            icon = DriverIconWire(kind = DriverIconKind.Builtin, key = "future"),
            brand = DriverBrandWire(glyph = "Q"),
        )
        val futureMark = session(agent = null, model = "claude-sonnet-4").copy(driver = future).agentMark!!
        assertNull(futureMark.kind)
        assertEquals("Quantum Agent", futureMark.name)
        assertEquals("Q", futureMark.glyph)

        // Extension-icon driver also degrades safely to letter tile in light and dark themes.
        val ext = DriverDescriptorWire(
            family = DriverFamily.Unknown("acme/nebula"),
            displayName = "Nebula CLI",
            icon = DriverIconWire(kind = DriverIconKind.Extension, path = "icons/nebula.svg"),
        )
        val extMark = session(agent = "acme/nebula").copy(driver = ext).agentMark!!
        assertNull(extMark.kind)
        assertEquals("Nebula CLI", extMark.name)

        rule.setContent {
            Column {
                PersonaTheme(darkTheme = false) { JAgentMark(futureMark, Modifier.testTag("light-future")) }
                PersonaTheme(darkTheme = true) { JAgentMark(extMark, Modifier.testTag("dark-ext")) }
            }
        }
        rule.onNodeWithText("Q", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("N", useUnmergedTree = true).assertExists()
        rule.onAllNodesWithContentDescription("Quantum Agent", useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodesWithContentDescription("Nebula CLI", useUnmergedTree = true).assertCountEquals(1)
    }

    @Test fun jAgentAvatarRendersBrandMarkStatusBadgeAndPreservesStatusTag() {
        val claude = session(agent = "claude", host = "herdr").agentMark!!
        val unknown = AgentMarkSpec(null, "Custom Bot", null)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column {
                    JAgentAvatar(
                        spec = claude,
                        status = Status.Working,
                        modifier = Modifier.testTag("avatar-working"),
                        spinning = true,
                        decorative = false,
                        statusBadgeTag = "badge-working",
                    )
                    JAgentAvatar(
                        spec = claude,
                        status = Status.Waiting,
                        modifier = Modifier.testTag("avatar-waiting"),
                        waiting = true,
                        statusBadgeTag = "badge-waiting",
                    )
                    JAgentAvatar(
                        spec = unknown,
                        status = Status.NeedsYou,
                        modifier = Modifier.testTag("avatar-unknown"),
                        dimmed = true,
                        statusBadgeTag = "badge-needs",
                    )
                }
            }
        }
        rule.onAllNodesWithContentDescription("Claude Code · herdr", useUnmergedTree = true).assertCountEquals(1)
        rule.onNodeWithText("C", useUnmergedTree = true).assertExists()
        rule.onAllNodes(androidx.compose.ui.test.hasTestTag("badge-working"), useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodes(androidx.compose.ui.test.hasTestTag("badge-waiting"), useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodes(androidx.compose.ui.test.hasTestTag("badge-needs"), useUnmergedTree = true).assertCountEquals(1)
    }
}
