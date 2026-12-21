package persona.spacepro

import android.content.Context
import android.content.ContextWrapper
import android.content.SharedPreferences
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.PrimaryDestination
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialCustomDeskPreset
import persona.spacepro.state.SpatialCustomPresetUpsertResult
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialTypographyScale
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspacePrefs
import persona.spacepro.state.SpatialWorkspaceSnapshot
import persona.spacepro.state.TerminalGeometry
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.SpatialTypographyMetrics
import java.io.File
import java.util.concurrent.ConcurrentHashMap
import javax.xml.parsers.DocumentBuilderFactory

class SpaceProWave27TypographyAndCustomPresetsTest {

    @Test
    fun typographyScaleMaintainsMonotonicHierarchyLineHeightsAndTerminalCellScaling() {
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey(null))
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey(""))
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey("unknown"))
        assertEquals(SpatialTypographyScale.Compact, SpatialTypographyScale.fromPrefKey("compact"))
        assertEquals(SpatialTypographyScale.Compact, SpatialTypographyScale.fromPrefKey(" COMPACT "))
        assertEquals(SpatialTypographyScale.Standard, SpatialTypographyScale.fromPrefKey("standard"))
        assertEquals(SpatialTypographyScale.Comfortable, SpatialTypographyScale.fromPrefKey("comfortable"))

        for (scale in SpatialTypographyScale.entries) {
            val hero = SpatialTypographyMetrics.heroTitleFontSp(scale)
            val h1 = SpatialTypographyMetrics.headingFontSp(1, scale)
            val title = SpatialTypographyMetrics.titleFontSp(scale)
            val h2 = SpatialTypographyMetrics.headingFontSp(2, scale)
            val h3 = SpatialTypographyMetrics.headingFontSp(3, scale)
            val subtitle = SpatialTypographyMetrics.subtitleFontSp(scale)
            val h4 = SpatialTypographyMetrics.headingFontSp(4, scale)
            val body = SpatialTypographyMetrics.bodyFontSp(scale)
            val h5 = SpatialTypographyMetrics.headingFontSp(5, scale)
            val h6 = SpatialTypographyMetrics.headingFontSp(6, scale)
            val meta = SpatialTypographyMetrics.metaFontSp(scale)

            assertEquals("H1 must match title scale at $scale", title, h1, 0.001f)
            assertEquals("H3 must match subtitle scale at $scale", subtitle, h3, 0.001f)
            assertEquals("H4 must match body scale at $scale", body, h4, 0.001f)
            assertEquals("H5 and H6 must share scale at $scale", h5, h6, 0.001f)

            assertTrue("hero > H1 at $scale ($hero vs $h1)", hero > h1)
            assertTrue("H1 > H2 at $scale ($h1 vs $h2)", h1 > h2)
            assertTrue("H2 > H3 at $scale ($h2 vs $h3)", h2 > h3)
            assertTrue("H3 > H4/body at $scale ($h3 vs $body)", h3 > body)
            assertTrue("body > H5 at $scale ($body vs $h5)", body > h5)
            assertTrue("H5 > meta at $scale ($h5 vs $meta)", h5 > meta)
            assertTrue("meta >= MIN_READABLE_SP at $scale ($meta)", meta >= SpatialTypographyScale.MIN_READABLE_SP)

            val rolePairs = listOf(
                "hero" to (hero to SpatialTypographyMetrics.heroTitleLineHeightSp(scale)),
                "title/H1" to (h1 to SpatialTypographyMetrics.headingLineHeightSp(1, scale)),
                "H2" to (h2 to SpatialTypographyMetrics.headingLineHeightSp(2, scale)),
                "subtitle/H3" to (h3 to SpatialTypographyMetrics.headingLineHeightSp(3, scale)),
                "body/H4" to (body to SpatialTypographyMetrics.headingLineHeightSp(4, scale)),
                "H5" to (h5 to SpatialTypographyMetrics.headingLineHeightSp(5, scale)),
                "meta" to (meta to SpatialTypographyMetrics.metaLineHeightSp(scale)),
            )
            for ((role, pair) in rolePairs) {
                val (fontSp, lineHeightSp) = pair
                assertTrue(
                    "$role lineHeight ($lineHeightSp) must be >= 1.2x fontSize ($fontSp) at $scale",
                    lineHeightSp >= fontSp * 1.2f,
                )
            }
        }

        // Terminal cell sizing scales monotonically with typography scale so PTY fit adjusts cleanly.
        val compactFit = TerminalGeometry.fit(
            widthDp = 720f,
            heightDp = 420f,
            cell = TerminalGeometry.estimateCell(
                fontSp = SpatialTypographyMetrics.metaFontSp(SpatialTypographyScale.Compact),
                lineSpacingDp = 6f,
                fontScale = 1f,
            ),
        )
        val standardFit = TerminalGeometry.fit(
            widthDp = 720f,
            heightDp = 420f,
            cell = TerminalGeometry.estimateCell(
                fontSp = SpatialTypographyMetrics.metaFontSp(SpatialTypographyScale.Standard),
                lineSpacingDp = 6f,
                fontScale = 1f,
            ),
        )
        val comfortableFit = TerminalGeometry.fit(
            widthDp = 720f,
            heightDp = 420f,
            cell = TerminalGeometry.estimateCell(
                fontSp = SpatialTypographyMetrics.metaFontSp(SpatialTypographyScale.Comfortable),
                lineSpacingDp = 6f,
                fontScale = 1f,
            ),
        )
        assertTrue(compactFit.cols >= standardFit.cols)
        assertTrue(standardFit.cols > comfortableFit.cols)
        assertTrue(standardFit.rows >= comfortableFit.rows)
    }

    @Test
    fun customPresetCodecIsNonDestructiveCodePointSafeStripsBuiltInPresetAndIsolatesKeys() {
        // Unicode whitespace (including CJK ideographic U+3000) collapses cleanly.
        assertEquals("Morning Review", SpatialWorkspacePrefs.normalizePresetName("  Morning\u3000\n\t  Review  "))
        assertEquals("", SpatialWorkspacePrefs.normalizePresetName("  \u3000 \n\t "))

        // Code-point truncation never splits UTF-16 emoji surrogate pairs.
        val emojiName = "🚀".repeat(SpatialCustomDeskPreset.MAX_NAME_LENGTH + 8)
        val normalizedEmoji = SpatialWorkspacePrefs.normalizePresetName(emojiName)
        assertEquals(
            SpatialCustomDeskPreset.MAX_NAME_LENGTH,
            normalizedEmoji.codePointCount(0, normalizedEmoji.length),
        )
        for (i in normalizedEmoji.indices) {
            val ch = normalizedEmoji[i]
            if (Character.isHighSurrogate(ch)) {
                assertTrue("Unpaired high surrogate at $i", i + 1 < normalizedEmoji.length && Character.isLowSurrogate(normalizedEmoji[i + 1]))
            }
        }

        // Hub storage keys are collision-resistant (punctuation variants and "legacy" never collide).
        val legacyKey = SpatialWorkspacePrefs.customPresetsStorageKeyForHub(null)
        assertEquals(legacyKey, SpatialWorkspacePrefs.customPresetsStorageKeyForHub("   "))
        val literalLegacyHubKey = SpatialWorkspacePrefs.customPresetsStorageKeyForHub("legacy")
        assertNotEquals(legacyKey, literalLegacyHubKey)
        assertNotEquals(
            SpatialWorkspacePrefs.customPresetsStorageKeyForHub("hub/alpha"),
            SpatialWorkspacePrefs.customPresetsStorageKeyForHub("hub_alpha"),
        )
        assertNotEquals(
            SpatialWorkspacePrefs.customPresetsStorageKeyForHub("hub-alpha"),
            SpatialWorkspacePrefs.customPresetsStorageKeyForHub("hub-beta"),
        )

        val snapWithFocusLeak = SpatialWorkspaceSnapshot(
            primaryDestination = PrimaryDestination.Agents,
            sidebarCollapsed = true,
            overviewOpen = true,
            detachedAgentKeys = listOf(SessionKey("mac-1", "s-1")),
            agentFilter = AgentQuickFilter.NeedsYou,
            activePreset = SpatialDeskPresetKind.Focus,
        )
        val snap2 = SpatialWorkspaceSnapshot(
            primaryDestination = PrimaryDestination.Assistant,
            sidebarCollapsed = false,
            overviewOpen = false,
        )

        // Blank name / empty snapshot return InvalidInput.
        assertEquals(
            SpatialCustomPresetUpsertResult.InvalidInput,
            SpatialWorkspacePrefs.upsertCustomPreset(emptyList(), "   ", snapWithFocusLeak),
        )
        assertEquals(
            SpatialCustomPresetUpsertResult.InvalidInput,
            SpatialWorkspacePrefs.upsertCustomPreset(emptyList(), "Empty", SpatialWorkspaceSnapshot()),
        )

        // Initial insert strips activePreset = Focus and canonicalizes detachedAgentKey.
        val firstRes = SpatialWorkspacePrefs.upsertCustomPreset(
            existing = emptyList(),
            rawName = "  Morning   Review ",
            snapshot = snapWithFocusLeak,
            nowMs = 1_000L,
            newId = { "preset-1" },
        ) as SpatialCustomPresetUpsertResult.Saved
        assertEquals("preset-1", firstRes.preset.id)
        assertEquals("Morning Review", firstRes.preset.name)
        assertNull("Custom presets must strip built-in activePreset identity", firstRes.preset.snapshot.activePreset)
        assertEquals(SessionKey("mac-1", "s-1"), firstRes.preset.snapshot.detachedAgentKey)
        assertNull(firstRes.replacedExistingId)

        // Duplicate name without allowOverwrite refuses silent overwrite.
        val dupRefused = SpatialWorkspacePrefs.upsertCustomPreset(
            existing = firstRes.presets,
            rawName = "morning review",
            snapshot = snap2,
            allowOverwrite = false,
            nowMs = 2_000L,
        )
        assertTrue(dupRefused is SpatialCustomPresetUpsertResult.DuplicateNameExists)
        assertEquals("preset-1", (dupRefused as SpatialCustomPresetUpsertResult.DuplicateNameExists).existing.id)

        // Explicit allowOverwrite replaces in-place preserving preset ID.
        val replaced = SpatialWorkspacePrefs.upsertCustomPreset(
            existing = firstRes.presets,
            rawName = "morning review",
            snapshot = snap2,
            allowOverwrite = true,
            nowMs = 2_500L,
        ) as SpatialCustomPresetUpsertResult.Saved
        assertEquals("preset-1", replaced.preset.id)
        assertEquals("preset-1", replaced.replacedExistingId)
        assertEquals(1, replaced.presets.size)
        assertEquals(PrimaryDestination.Assistant, replaced.preset.snapshot.primaryDestination)

        // Fill to MAX_CUSTOM_PRESETS (6): inserting a 7th distinct name returns CapReached (zero eviction!).
        var list = replaced.presets
        for (i in 2..SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS) {
            val res = SpatialWorkspacePrefs.upsertCustomPreset(
                existing = list,
                rawName = "Desk $i",
                snapshot = snapWithFocusLeak,
                nowMs = 3_000L + i,
                newId = { "preset-$i" },
            ) as SpatialCustomPresetUpsertResult.Saved
            list = res.presets
        }
        assertEquals(SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS, list.size)

        val capBlocked = SpatialWorkspacePrefs.upsertCustomPreset(
            existing = list,
            rawName = "Desk Overflow",
            snapshot = snap2,
            nowMs = 9_999L,
            newId = { "preset-overflow" },
        )
        assertEquals(SpatialCustomPresetUpsertResult.CapReached, capBlocked)

        // At cap (6/6), explicitly replacing an existing name still succeeds without exceeding cap.
        val capReplace = SpatialWorkspacePrefs.upsertCustomPreset(
            existing = list,
            rawName = "Desk 2",
            snapshot = snap2,
            allowOverwrite = true,
            nowMs = 10_000L,
        ) as SpatialCustomPresetUpsertResult.Saved
        assertEquals(SpatialWorkspacePrefs.MAX_CUSTOM_PRESETS, capReplace.presets.size)
        assertEquals("preset-2", capReplace.replacedExistingId)

        // Encode/decode round-trip preserves exact data and tolerates corrupt JSON.
        val encoded = SpatialWorkspacePrefs.encodeCustomPresets(capReplace.presets)
        val decoded = SpatialWorkspacePrefs.decodeCustomPresets(encoded)
        assertEquals(capReplace.presets, decoded)
        assertTrue(SpatialWorkspacePrefs.decodeCustomPresets("{not-an-array").isEmpty())
        assertTrue(SpatialWorkspacePrefs.decodeCustomPresets("[123, {\"id\":\"bad\"}]").isEmpty())
    }

    @Test
    fun controllerPersistsPerServerIsolatesAndFencesCustomPresetsAndClearsStaleActiveMarker() {
        val prefsCtx = InMemoryPrefsContext()
        val controller = SpatialAppController()
        val machine = Machine(id = "mac-studio", name = "Mac Studio", online = true)
        val agentSession = Session(
            machineId = machine.id,
            sessionId = "agent-1",
            title = "Build Verification",
            assistant = false,
            state = "working",
        )
        val assistantSession = Session(
            machineId = machine.id,
            sessionId = "assistant-main",
            title = "Main Chat",
            assistant = true,
            state = "idle",
        )

        // Typography scale persists to SharedPreferences and survives disconnect.
        controller.setSpatialTypographyScale(prefsCtx, SpatialTypographyScale.Comfortable)
        assertEquals(SpatialTypographyScale.Comfortable, controller.state.value.spatialTypographyScale)
        assertEquals(
            SpatialTypographyScale.Comfortable,
            SpatialTypographyScale.fromPrefKey(SpatialLocale.loadTypographyScaleKey(prefsCtx)),
        )

        // Seed connected live hub A with Focus active and a separate built-in savedWorkspace.
        val originalQuickSave = SpatialWorkspaceSnapshot(
            primaryDestination = PrimaryDestination.Assistant,
            sidebarCollapsed = false,
        )
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(
                    hubAddress = "https://hub-a.example.test",
                    hubId = "hub-server-a",
                    connectionState = ConnectionState.Online,
                ),
                spatialTypographyScale = SpatialTypographyScale.Comfortable,
                primaryDestination = PrimaryDestination.Agents,
                sidebarCollapsed = true,
                activeDeskPreset = SpatialDeskPresetKind.Focus,
                savedWorkspace = originalQuickSave,
                machines = listOf(machine),
                sessions = listOf(assistantSession, agentSession),
                mainAssistantSessionId = assistantSession.sessionId,
                selectedAssistantSessionKey = assistantSession.key,
                selectedAgentSessionKey = agentSession.key,
            ),
        )
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        // Stale generation save is rejected and writes nothing to disk.
        val staleSave = controller.saveCustomDeskPreset(
            context = prefsCtx,
            name = "Stale Gen Preset",
            expectedHubGen = hubGen + 99L,
        )
        assertEquals(SpatialCustomPresetUpsertResult.InvalidInput, staleSave)
        assertTrue(SpatialWorkspacePrefs.loadCustomPresets(prefsCtx, hubId = null).isEmpty())

        // Valid save persists to disk, does NOT clobber savedWorkspace, and strips activePreset=Focus.
        val savedRes = controller.saveCustomDeskPreset(
            context = prefsCtx,
            name = "Agents Review",
            expectedHubGen = hubGen,
        ) as SpatialCustomPresetUpsertResult.Saved
        assertEquals("Agents Review", savedRes.preset.name)
        assertNull(savedRes.preset.snapshot.activePreset)
        assertEquals(savedRes.preset.id, controller.state.value.activeCustomDeskPresetId)
        assertEquals(originalQuickSave, controller.state.value.savedWorkspace)
        assertEquals(listOf(savedRes.preset), SpatialWorkspacePrefs.loadCustomPresets(prefsCtx, hubId = null))

        // Duplicate save without allowOverwrite refuses overwrite and leaves disk unchanged.
        val dupRes = controller.saveCustomDeskPreset(
            context = prefsCtx,
            name = "agents review",
            allowOverwrite = false,
            expectedHubGen = hubGen,
        )
        assertTrue(dupRes is SpatialCustomPresetUpsertResult.DuplicateNameExists)

        // Manual layout divergence clears activeCustomDeskPresetId immediately so it never goes stale.
        controller.toggleSidebarCollapsed(prefsCtx)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        // Apply custom preset restores PrimaryDestination.Agents + sidebarCollapsed=true without clobbering savedWorkspace.
        controller.selectPrimaryDestination(PrimaryDestination.Assistant, expectedHubGen = hubGen)
        assertEquals(PrimaryDestination.Assistant, controller.state.value.primaryDestination)
        assertTrue(controller.applyCustomDeskPreset(prefsCtx, savedRes.preset.id, expectedHubGen = hubGen))
        assertEquals(PrimaryDestination.Agents, controller.state.value.primaryDestination)
        assertTrue(controller.state.value.sidebarCollapsed)
        assertEquals(savedRes.preset.id, controller.state.value.activeCustomDeskPresetId)
        assertNull(controller.state.value.activeDeskPreset)
        assertEquals(originalQuickSave, controller.state.value.savedWorkspace)

        // Selecting a different primary destination clears activeCustomDeskPresetId.
        controller.selectPrimaryDestination(PrimaryDestination.Assistant, expectedHubGen = hubGen)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        // Re-apply and verify saveCurrentDeskLayout also clears activeCustomDeskPresetId.
        assertTrue(controller.applyCustomDeskPreset(prefsCtx, savedRes.preset.id, expectedHubGen = hubGen))
        assertEquals(savedRes.preset.id, controller.state.value.activeCustomDeskPresetId)
        assertNotNull(controller.saveCurrentDeskLayout(prefsCtx, expectedHubGen = hubGen))
        assertNull(controller.state.value.activeCustomDeskPresetId)

        // Delete removes preset from both memory and SharedPreferences.
        assertTrue(controller.deleteCustomDeskPreset(prefsCtx, savedRes.preset.id, expectedHubGen = hubGen))
        assertTrue(controller.state.value.customDeskPresets.isEmpty())
        assertTrue(SpatialWorkspacePrefs.loadCustomPresets(prefsCtx, hubId = null).isEmpty())

        // Disconnect preserves typography scale while clearing active custom presets from UI state.
        val savedBeforeDisconnect = controller.saveCustomDeskPreset(
            context = prefsCtx,
            name = "Before Disconnect",
            expectedHubGen = hubGen,
        ) as SpatialCustomPresetUpsertResult.Saved
        assertEquals(1, controller.state.value.customDeskPresets.size)
        controller.disconnectHub(context = prefsCtx)
        assertEquals(SpatialTypographyScale.Comfortable, controller.state.value.spatialTypographyScale)
        assertTrue(controller.state.value.customDeskPresets.isEmpty())
        assertNull(controller.state.value.activeCustomDeskPresetId)

        // Per-server isolation on disk: Hub A presets never bleed into Hub B.
        SpatialWorkspacePrefs.saveCustomPresets(prefsCtx, listOf(savedBeforeDisconnect.preset), hubId = "hub-server-a")
        assertEquals(1, SpatialWorkspacePrefs.loadCustomPresets(prefsCtx, hubId = "hub-server-a").size)
        assertTrue(SpatialWorkspacePrefs.loadCustomPresets(prefsCtx, hubId = "hub-server-b").isEmpty())
    }

    @Test
    fun manualFilterAndCompanionCloseDivergenceClearsActiveCustomPresetWhileUnrelatedClosePreservesIt() {
        val prefsCtx = InMemoryPrefsContext()
        val controller = SpatialAppController()
        val machineA = Machine(id = "mac-a", name = "Mac A", online = true)
        val machineB = Machine(id = "mac-b", name = "Mac B", online = true)
        val agentA = Session(
            machineId = machineA.id,
            sessionId = "agent-a",
            title = "Agent A",
            assistant = false,
            state = "working",
        )
        val agentB = Session(
            machineId = machineB.id,
            sessionId = "agent-b",
            title = "Agent B",
            assistant = false,
            state = "idle",
        )
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(
                    hubAddress = "https://hub-a.example.test",
                    hubId = "hub-a",
                    connectionState = ConnectionState.Online,
                ),
                primaryDestination = PrimaryDestination.Assistant,
                machines = listOf(machineA, machineB),
                sessions = listOf(agentA, agentB),
                selectedAgentSessionKey = agentA.key,
            ),
        )
        val hubGen = controller.state.value.machineTelemetry.hubGeneration

        // Attach Overview, Remote Screen (mac-a), and Detached Agent (agent-a), then save as a custom preset.
        val overviewId = controller.attachOverviewWindow()
        val screenAId = controller.attachRemoteScreenWindow(machineA.id, expectedHubGen = hubGen)
        val agentAId = controller.attachDetachedAgentWindow(agentA.key, expectedHubGen = hubGen)
        assertNotNull(overviewId)
        assertNotNull(screenAId)
        assertNotNull(agentAId)

        val saved = controller.saveCustomDeskPreset(
            context = prefsCtx,
            name = "Full Companion Desk",
            expectedHubGen = hubGen,
        ) as SpatialCustomPresetUpsertResult.Saved
        val presetId = saved.preset.id
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)

        // Closing an UNRELATED companion window (agent-b / mac-b) must NOT clear the active custom preset marker.
        val screenBId = controller.attachRemoteScreenWindow(machineB.id, expectedHubGen = hubGen)
        val agentBId = controller.attachDetachedAgentWindow(agentB.key, expectedHubGen = hubGen)
        controller.detachRemoteScreenWindow(machineB.id, expectedHubGen = hubGen, attachmentId = screenBId)
        controller.detachAgentWindow(agentB.key, expectedHubGen = hubGen, attachmentId = agentBId)
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)

        // Manual destination & filter mutations clear the active custom preset marker.
        controller.openComputerSessions(machineA.id, expectedHubGen = hubGen)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        assertTrue(controller.applyCustomDeskPreset(null, presetId, expectedHubGen = hubGen))
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)
        controller.selectMachineFilter(machineB.id, expectedHubGen = hubGen)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        assertTrue(controller.applyCustomDeskPreset(null, presetId, expectedHubGen = hubGen))
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)
        controller.selectAgentFilter(AgentQuickFilter.NeedsYou)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        assertTrue(controller.applyCustomDeskPreset(null, presetId, expectedHubGen = hubGen))
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)
        controller.focusComputerAgents(machineB.id, expectedHubGen = hubGen)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        // Manually closing Overview, Remote Screen (mac-a), or Detached Agent (agent-a) owned by the preset clears marker.
        assertTrue(controller.applyCustomDeskPreset(null, presetId, expectedHubGen = hubGen))
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)
        controller.detachOverviewWindow(overviewId)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        assertTrue(controller.applyCustomDeskPreset(null, presetId, expectedHubGen = hubGen))
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)
        controller.detachRemoteScreenWindow(machineA.id, expectedHubGen = hubGen, attachmentId = screenAId)
        assertNull(controller.state.value.activeCustomDeskPresetId)

        assertTrue(controller.applyCustomDeskPreset(null, presetId, expectedHubGen = hubGen))
        assertEquals(presetId, controller.state.value.activeCustomDeskPresetId)
        controller.detachAgentWindow(agentA.key, expectedHubGen = hubGen, attachmentId = agentAId)
        assertNull(controller.state.value.activeCustomDeskPresetId)
    }

    @Test
    fun wave27StringsAndPluralsHaveExactThreeLocaleParityAndMatchingFormatSpecifiers() {
        val moduleRoot = resolveSpaceProModuleRoot()
        val enXml = File(moduleRoot, "src/main/res/values/strings.xml")
        val zhXml = File(moduleRoot, "src/main/res/values-zh/strings.xml")
        val jaXml = File(moduleRoot, "src/main/res/values-ja/strings.xml")

        val enStrings = parseStrings(enXml)
        val zhStrings = parseStrings(zhXml)
        val jaStrings = parseStrings(jaXml)

        val requiredStringKeys = listOf(
            "spacepro_typography_scale_title",
            "spacepro_typography_scale_subtitle",
            "spacepro_typography_scale_compact",
            "spacepro_typography_scale_standard",
            "spacepro_typography_scale_comfortable",
            "spacepro_typography_scale_preview_title",
            "spacepro_typography_scale_preview_meta",
            "spacepro_desk_custom_presets_title",
            "spacepro_desk_custom_presets_count",
            "spacepro_desk_custom_preset_name_placeholder",
            "spacepro_desk_custom_preset_save",
            "spacepro_desk_custom_preset_apply",
            "spacepro_desk_custom_presets_empty",
            "spacepro_desk_custom_preset_delete",
            "spacepro_desk_custom_preset_confirm_delete",
            "spacepro_desk_custom_preset_replace_prompt",
            "spacepro_desk_custom_preset_replace_confirm",
            "spacepro_desk_custom_preset_cap_hint",
            "spacepro_desk_custom_preset_save_failed",
            "spacepro_desk_custom_preset_apply_failed",
        )
        for (key in requiredStringKeys) {
            val enVal = enStrings[key]
            val zhVal = zhStrings[key]
            val jaVal = jaStrings[key]
            assertNotNull("Missing en string $key", enVal)
            assertNotNull("Missing zh string $key", zhVal)
            assertNotNull("Missing ja string $key", jaVal)
            assertTrue("Blank en string $key", enVal!!.isNotBlank())
            assertTrue("Blank zh string $key", zhVal!!.isNotBlank())
            assertTrue("Blank ja string $key", jaVal!!.isNotBlank())
            val enFmt = extractFormatSpecifiers(enVal)
            assertEquals("zh format specifier mismatch for $key", enFmt, extractFormatSpecifiers(zhVal))
            assertEquals("ja format specifier mismatch for $key", enFmt, extractFormatSpecifiers(jaVal))
        }

        // Verify <plurals> companion count parity and format specifiers across all 3 locales.
        val enPlurals = parsePlurals(enXml)
        val zhPlurals = parsePlurals(zhXml)
        val jaPlurals = parsePlurals(jaXml)
        val pluralKey = "spacepro_desk_custom_preset_summary_windows"
        val enForms = enPlurals[pluralKey]
        val zhForms = zhPlurals[pluralKey]
        val jaForms = jaPlurals[pluralKey]
        assertNotNull("Missing en plurals $pluralKey", enForms)
        assertNotNull("Missing zh plurals $pluralKey", zhForms)
        assertNotNull("Missing ja plurals $pluralKey", jaForms)
        assertTrue("en plurals must declare 'one' and 'other'", enForms!!.keys.containsAll(setOf("one", "other")))
        assertTrue("zh plurals must declare 'other'", zhForms!!.containsKey("other"))
        assertTrue("ja plurals must declare 'other'", jaForms!!.containsKey("other"))
        val expectedPluralFmt = extractFormatSpecifiers(enForms.getValue("other"))
        assertEquals(expectedPluralFmt, extractFormatSpecifiers(enForms.getValue("one")))
        assertEquals(expectedPluralFmt, extractFormatSpecifiers(zhForms.getValue("other")))
        assertEquals(expectedPluralFmt, extractFormatSpecifiers(jaForms.getValue("other")))
    }

    private fun extractFormatSpecifiers(text: String): List<String> =
        FORMAT_SPECIFIER_REGEX.findAll(text).map { it.value }.sorted().toList()

    private fun resolveSpaceProModuleRoot(): File {
        var cur: File? = File(System.getProperty("user.dir") ?: ".").canonicalFile
        while (cur != null) {
            val direct = File(cur, "src/main/res/values/strings.xml")
            if (direct.isFile) return cur
            val underAndroid = File(cur, "android/spacepro/src/main/res/values/strings.xml")
            if (underAndroid.isFile) return File(cur, "android/spacepro")
            val siblingSpacepro = File(cur, "spacepro/src/main/res/values/strings.xml")
            if (siblingSpacepro.isFile) return File(cur, "spacepro")
            cur = cur.parentFile
        }
        error("Could not locate android/spacepro module root from ${System.getProperty("user.dir")}")
    }

    private fun parseStrings(file: File): Map<String, String> {
        val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = doc.getElementsByTagName("string")
        val map = LinkedHashMap<String, String>(nodes.length)
        for (i in 0 until nodes.length) {
            val node = nodes.item(i)
            val name = node.attributes?.getNamedItem("name")?.nodeValue ?: continue
            map[name] = node.textContent
        }
        return map
    }

    private fun parsePlurals(file: File): Map<String, Map<String, String>> {
        val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val pluralNodes = doc.getElementsByTagName("plurals")
        val result = LinkedHashMap<String, Map<String, String>>(pluralNodes.length)
        for (i in 0 until pluralNodes.length) {
            val node = pluralNodes.item(i)
            val name = node.attributes?.getNamedItem("name")?.nodeValue ?: continue
            val items = LinkedHashMap<String, String>()
            val children = node.childNodes
            for (j in 0 until children.length) {
                val child = children.item(j)
                if (child.nodeName == "item") {
                    val qty = child.attributes?.getNamedItem("quantity")?.nodeValue ?: continue
                    items[qty] = child.textContent
                }
            }
            result[name] = items
        }
        return result
    }

    /** Lightweight pure-JVM Context + SharedPreferences double for testing real persistence & isolation. */
    private class InMemoryPrefsContext : ContextWrapper(null) {
        private val buckets = ConcurrentHashMap<String, InMemorySharedPreferences>()

        override fun getApplicationContext(): Context = this

        override fun getSharedPreferences(name: String?, mode: Int): SharedPreferences =
            buckets.computeIfAbsent(name ?: "default") { InMemorySharedPreferences() }
    }

    private class InMemorySharedPreferences : SharedPreferences {
        private val values = ConcurrentHashMap<String, Any>()

        override fun getAll(): MutableMap<String, *> = HashMap(values)
        override fun getString(key: String?, defValue: String?): String? =
            if (key == null) defValue else (values[key] as? String) ?: defValue
        override fun getStringSet(key: String?, defValues: MutableSet<String>?): MutableSet<String>? = defValues
        override fun getInt(key: String?, defValue: Int): Int =
            if (key == null) defValue else (values[key] as? Int) ?: defValue
        override fun getLong(key: String?, defValue: Long): Long =
            if (key == null) defValue else (values[key] as? Long) ?: defValue
        override fun getFloat(key: String?, defValue: Float): Float =
            if (key == null) defValue else (values[key] as? Float) ?: defValue
        override fun getBoolean(key: String?, defValue: Boolean): Boolean =
            if (key == null) defValue else (values[key] as? Boolean) ?: defValue
        override fun contains(key: String?): Boolean = key != null && values.containsKey(key)
        override fun registerOnSharedPreferenceChangeListener(listener: SharedPreferences.OnSharedPreferenceChangeListener?) {}
        override fun unregisterOnSharedPreferenceChangeListener(listener: SharedPreferences.OnSharedPreferenceChangeListener?) {}

        override fun edit(): SharedPreferences.Editor = object : SharedPreferences.Editor {
            private val pending = LinkedHashMap<String, Any?>()
            private var clearFirst = false

            override fun putString(key: String?, value: String?) = apply { if (key != null) pending[key] = value }
            override fun putStringSet(key: String?, values: MutableSet<String>?) = this
            override fun putInt(key: String?, value: Int) = apply { if (key != null) pending[key] = value }
            override fun putLong(key: String?, value: Long) = apply { if (key != null) pending[key] = value }
            override fun putFloat(key: String?, value: Float) = apply { if (key != null) pending[key] = value }
            override fun putBoolean(key: String?, value: Boolean) = apply { if (key != null) pending[key] = value }
            override fun remove(key: String?) = apply { if (key != null) pending[key] = null }
            override fun clear() = apply { clearFirst = true }
            override fun commit(): Boolean {
                apply()
                return true
            }
            override fun apply() {
                synchronized(this@InMemorySharedPreferences) {
                    if (clearFirst) values.clear()
                    for ((k, v) in pending) {
                        if (v == null) values.remove(k) else values[k] = v
                    }
                }
            }
        }
    }

    private companion object {
        val FORMAT_SPECIFIER_REGEX = Regex("%\\d+\\$[sd]")
    }
}
