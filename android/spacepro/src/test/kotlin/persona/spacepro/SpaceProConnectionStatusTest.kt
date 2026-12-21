package persona.spacepro

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.luminance
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCompat
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialAppController
import persona.spacepro.ui.SpatialConnectionRecoveryAction
import persona.spacepro.ui.SpatialConnectionTone
import persona.spacepro.ui.SpatialPalettes
import persona.spacepro.ui.bannerGuidanceColor
import persona.spacepro.ui.bannerSurfaceColor
import persona.spacepro.ui.bannerTitleColor
import persona.spacepro.ui.coreOrHubErrorRes
import persona.spacepro.ui.dotColor
import persona.spacepro.ui.labelColor
import persona.spacepro.ui.labelRes
import persona.spacepro.ui.spatialPresentation

class SpaceProConnectionStatusTest {
    @Test
    fun allNineConnectionStatesMapToDistinctBadgesStatusesGuidanceAndActions() {
        val online = ConnectionState.Online.spatialPresentation()
        assertEquals(SpatialConnectionTone.Online, online.tone)
        assertEquals(R.string.spacepro_hub_live_connected, online.badgeRes)
        assertEquals(R.string.spacepro_hub_live_connected, online.statusRes)
        assertNull(online.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.None, online.recoveryAction)
        assertFalse(online.showsRecoveryBanner)

        val connecting = ConnectionState.Connecting.spatialPresentation()
        assertEquals(SpatialConnectionTone.Connecting, connecting.tone)
        assertEquals(R.string.spacepro_connecting_badge, connecting.badgeRes)
        assertEquals(R.string.spacepro_connecting_badge, connecting.statusRes)
        assertNull(connecting.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.None, connecting.recoveryAction)
        assertFalse(connecting.showsRecoveryBanner)

        val updating = ConnectionState.Updating.spatialPresentation()
        assertEquals(SpatialConnectionTone.Connecting, updating.tone)
        assertEquals(R.string.spacepro_connection_updating_badge, updating.badgeRes)
        assertEquals(R.string.spacepro_connection_updating_status, updating.statusRes)
        assertNull(updating.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.None, updating.recoveryAction)
        assertFalse(updating.showsRecoveryBanner)

        val waiting = ConnectionState.WaitingForNetwork.spatialPresentation()
        assertEquals(SpatialConnectionTone.Offline, waiting.tone)
        assertEquals(R.string.spacepro_connection_waiting_network_badge, waiting.badgeRes)
        assertEquals(R.string.spacepro_connection_waiting_network_status, waiting.statusRes)
        assertEquals(R.string.spacepro_connection_waiting_network_guidance, waiting.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.OpenNetworkSettings, waiting.recoveryAction)
        assertTrue(waiting.showsRecoveryBanner)

        val localNet = ConnectionState.NeedsLocalNetworkPermission.spatialPresentation()
        assertEquals(SpatialConnectionTone.Warning, localNet.tone)
        assertEquals(R.string.spacepro_connection_local_network_badge, localNet.badgeRes)
        assertEquals(R.string.spacepro_connection_local_network_status, localNet.statusRes)
        assertEquals(R.string.spacepro_connection_local_network_guidance, localNet.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.OpenAppSettings, localNet.recoveryAction)
        assertTrue(localNet.showsRecoveryBanner)

        val appTooOld = ConnectionState.AppTooOld.spatialPresentation()
        assertEquals(SpatialConnectionTone.Warning, appTooOld.tone)
        assertEquals(R.string.spacepro_connection_app_too_old, appTooOld.badgeRes)
        assertEquals(R.string.spacepro_connection_app_too_old, appTooOld.statusRes)
        assertEquals(R.string.spacepro_connection_app_too_old_guidance, appTooOld.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.Reconnect, appTooOld.recoveryAction)
        assertTrue(appTooOld.showsRecoveryBanner)

        val hubTooOld = ConnectionState.HubTooOld.spatialPresentation()
        assertEquals(SpatialConnectionTone.Warning, hubTooOld.tone)
        assertEquals(R.string.spacepro_connection_hub_too_old, hubTooOld.badgeRes)
        assertEquals(R.string.spacepro_connection_hub_too_old, hubTooOld.statusRes)
        assertEquals(R.string.spacepro_connection_hub_too_old_guidance, hubTooOld.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.Reconnect, hubTooOld.recoveryAction)
        assertTrue(hubTooOld.showsRecoveryBanner)

        val certMismatch = ConnectionState.CertificateMismatch.spatialPresentation()
        assertEquals(SpatialConnectionTone.Warning, certMismatch.tone)
        assertEquals(R.string.spacepro_connection_cert_mismatch_badge, certMismatch.badgeRes)
        assertEquals(R.string.spacepro_connection_cert_mismatch_status, certMismatch.statusRes)
        assertEquals(R.string.spacepro_connection_cert_mismatch_guidance, certMismatch.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.RepairConnection, certMismatch.recoveryAction)
        assertTrue(certMismatch.showsRecoveryBanner)

        val revoked = ConnectionState.Revoked.spatialPresentation()
        assertEquals(SpatialConnectionTone.Warning, revoked.tone)
        assertEquals(R.string.spacepro_connection_revoked_badge, revoked.badgeRes)
        assertEquals(R.string.spacepro_connection_revoked_status, revoked.statusRes)
        assertEquals(R.string.spacepro_connection_revoked_guidance, revoked.guidanceRes)
        assertEquals(SpatialConnectionRecoveryAction.RepairConnection, revoked.recoveryAction)
        assertTrue(revoked.showsRecoveryBanner)

        val allPresentations = ConnectionState.entries.map { it.spatialPresentation() }
        assertEquals(9, ConnectionState.entries.size)
        assertEquals(
            "Every ConnectionState must map to a unique badge string",
            ConnectionState.entries.size,
            allPresentations.map { it.badgeRes }.toSet().size,
        )
        assertEquals(
            "Every ConnectionState must map to a unique status string",
            ConnectionState.entries.size,
            allPresentations.map { it.statusRes }.toSet().size,
        )
        val guidanceIds = allPresentations.mapNotNull { it.guidanceRes }
        assertEquals("Six recovery states must carry unique guidance strings", 6, guidanceIds.toSet().size)
        for (presentation in allPresentations) {
            if (presentation.showsRecoveryBanner) {
                assertNotEquals(SpatialConnectionRecoveryAction.None, presentation.recoveryAction)
                assertNotNull(presentation.recoveryAction.labelRes())
            } else {
                assertEquals(SpatialConnectionRecoveryAction.None, presentation.recoveryAction)
                assertNull(presentation.recoveryAction.labelRes())
            }
        }
    }

    @Test
    fun warningAndOfflineBannerColorsMeetContrastInLightAndDarkPalettes() {
        for (palette in listOf(SpatialPalettes.Light, SpatialPalettes.Dark)) {
            val onlineDot = SpatialConnectionTone.Online.dotColor(palette)
            val connectingDot = SpatialConnectionTone.Connecting.dotColor(palette)
            val warningDot = SpatialConnectionTone.Warning.dotColor(palette)
            val offlineDot = SpatialConnectionTone.Offline.dotColor(palette)

            assertEquals(palette.workingDot, warningDot)
            assertNotEquals(warningDot, onlineDot)
            assertNotEquals(warningDot, connectingDot)
            assertNotEquals(warningDot, offlineDot)

            val warningLabel = SpatialConnectionTone.Warning.labelColor(palette)
            assertEquals(palette.cautionText, warningLabel)
            assertNotEquals(warningLabel, SpatialConnectionTone.Online.labelColor(palette))
            assertNotEquals(warningLabel, SpatialConnectionTone.Offline.labelColor(palette))

            val backdrop = if (palette.isDark) Color.Black else Color.White

            val warningSurface = SpatialConnectionTone.Warning.bannerSurfaceColor(palette).compositeOver(backdrop)
            assertTrue(
                "Expected readable caution title contrast on warning banner (isDark=${palette.isDark})",
                contrastRatio(warningSurface, SpatialConnectionTone.Warning.bannerTitleColor(palette)) >= 4.5f,
            )
            assertTrue(
                "Expected readable caution guidance contrast on warning banner (isDark=${palette.isDark})",
                contrastRatio(warningSurface, SpatialConnectionTone.Warning.bannerGuidanceColor(palette)) >= 4.5f,
            )

            val offlineSurface = SpatialConnectionTone.Offline.bannerSurfaceColor(palette).compositeOver(backdrop)
            assertTrue(
                "Expected readable offline title contrast on offline banner (isDark=${palette.isDark})",
                contrastRatio(offlineSurface, SpatialConnectionTone.Offline.bannerTitleColor(palette)) >= 4.5f,
            )
            assertTrue(
                "Expected readable offline guidance contrast on offline banner (isDark=${palette.isDark})",
                contrastRatio(offlineSurface, SpatialConnectionTone.Offline.bannerGuidanceColor(palette)) >= 4.5f,
            )
        }
    }

    @Test
    fun incompatibleErrorFormattingDistinguishesAppTooOldAndHubTooOldAcrossLocales() {
        val appTooOldErr = HubFailure(
            kind = HubError.Incompatible,
            status = 409,
            code = HubCompat.CodeAppTooOld,
            message = "HTTP 409",
        )
        val hubTooOldErr = HubFailure(
            kind = HubError.Incompatible,
            status = 409,
            code = HubCompat.CodeHubTooOld,
            message = "HTTP 409",
        )
        val genericIncompatible = HubFailure(
            kind = HubError.Incompatible,
            status = 409,
            code = "incompatible",
            message = "HTTP 409",
        )

        for (lang in listOf("en", "zh-Hans", "ja")) {
            assertEquals("hub_err_app_too_old", SpatialAppController.formatUserFacingError(appTooOldErr, lang))
            assertEquals("hub_err_hub_too_old", SpatialAppController.formatUserFacingError(hubTooOldErr, lang))
            assertEquals("hub_err_incompatible", SpatialAppController.formatUserFacingError(genericIncompatible, lang))
        }

        assertEquals(R.string.spacepro_connection_app_too_old_guidance, coreOrHubErrorRes("hub_err_app_too_old"))
        assertEquals(R.string.spacepro_connection_hub_too_old_guidance, coreOrHubErrorRes("hub_err_hub_too_old"))
        assertEquals(R.string.spacepro_err_hub_incompatible, coreOrHubErrorRes("hub_err_incompatible"))
    }

    private fun contrastRatio(a: Color, b: Color): Float {
        val l1 = maxOf(a.luminance(), b.luminance())
        val l2 = minOf(a.luminance(), b.luminance())
        return (l1 + 0.05f) / (l2 + 0.05f)
    }
}
