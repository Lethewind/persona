package persona.spacepro.ui

import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Outline
import android.net.Uri
import android.net.http.SslError
import android.view.View
import android.view.ViewGroup
import android.view.ViewOutlineProvider
import android.webkit.PermissionRequest
import android.webkit.SslErrorHandler
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebView
import android.webkit.WebViewClient
import java.io.ByteArrayInputStream
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.LinearProgressIndicator
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.core.hub.HubWebViewAuth
import persona.spacepro.R
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.HubTlsPin
import persona.spacepro.state.HubWebAccess
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TokenUsageSummary

internal enum class HubWebPinState {
    Checking,
    Verified,
    Failed,
}

@StringRes
fun hubWebDestinationTitleRes(destination: HubWebDestination): Int = when (destination) {
    HubWebDestination.Inbox -> R.string.spacepro_nav_inbox
    HubWebDestination.Todos -> R.string.spacepro_nav_todos
    HubWebDestination.Knowledge -> R.string.spacepro_nav_knowledge
    HubWebDestination.TokenUsage -> R.string.spacepro_nav_usage
    HubWebDestination.Machines -> R.string.spacepro_nav_machines_files
    HubWebDestination.Extensions -> R.string.spacepro_nav_extensions
    HubWebDestination.Settings -> R.string.spacepro_nav_full_settings
}

@DrawableRes
fun hubWebDestinationIconRes(destination: HubWebDestination): Int = when (destination) {
    HubWebDestination.Inbox -> R.drawable.ic_spacepro_inbox
    HubWebDestination.Todos -> R.drawable.ic_spacepro_todos
    HubWebDestination.Knowledge -> R.drawable.ic_spacepro_knowledge
    HubWebDestination.TokenUsage -> R.drawable.ic_spacepro_usage
    HubWebDestination.Machines -> R.drawable.ic_spacepro_folder
    HubWebDestination.Extensions -> R.drawable.ic_spacepro_extensions
    HubWebDestination.Settings -> R.drawable.ic_spacepro_settings
}

/**
 * Shared SPKI TLS pin preflight gate used by both [HubParityWebPane] and [RemoteScreenWindow]:
 * blocks public cleartext HTTP origins and verifies SPKI fingerprints before any authenticated WebView loads.
 */
internal fun resolveInitialPinnedHubTlsState(
    hubUrl: String,
    hubFingerprint: String?,
    systemTrusted: Boolean,
): Pair<HubWebPinState, String?> {
    val trimmedUrl = hubUrl.trim()
    val allowedUrl = HubScreenPage.isAllowedHubUrl(trimmedUrl)
    if (!allowedUrl) return HubWebPinState.Failed to null
    val expectedPin = hubFingerprint?.trim()?.takeIf(String::isNotEmpty)
    val pinForPreflight = if (!systemTrusted && trimmedUrl.startsWith("https://", ignoreCase = true)) {
        expectedPin
    } else {
        null
    }
    val initial = if (pinForPreflight != null) HubWebPinState.Checking else HubWebPinState.Verified
    return initial to pinForPreflight
}

@Composable
internal fun PinnedHubTlsGate(
    hubUrl: String,
    hubFingerprint: String?,
    systemTrusted: Boolean,
    reloadNonce: Int,
    @StringRes checkingTextRes: Int,
    modifier: Modifier = Modifier,
    content: @Composable (expectedPin: String?) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val allowedUrl = HubScreenPage.isAllowedHubUrl(hubUrl)
    val expectedPin = hubFingerprint?.trim()?.takeIf(String::isNotEmpty)
    val (initialPinState, pinForPreflight) = resolveInitialPinnedHubTlsState(
        hubUrl = hubUrl,
        hubFingerprint = hubFingerprint,
        systemTrusted = systemTrusted,
    )

    var pinState by remember(hubUrl, pinForPreflight, allowedUrl, reloadNonce) {
        mutableStateOf(initialPinState)
    }

    LaunchedEffect(hubUrl, pinForPreflight, allowedUrl, reloadNonce) {
        if (!allowedUrl) {
            pinState = HubWebPinState.Failed
            return@LaunchedEffect
        }
        if (pinForPreflight == null) {
            pinState = HubWebPinState.Verified
            return@LaunchedEffect
        }
        pinState = HubWebPinState.Checking
        val ok = withContext(Dispatchers.IO) {
            HubTlsPin.verifyPinnedHubTls(hubUrl, pinForPreflight)
        }
        pinState = if (ok) HubWebPinState.Verified else HubWebPinState.Failed
    }

    when (pinState) {
        HubWebPinState.Checking -> Box(
            modifier = modifier
                .fillMaxSize()
                .readingSurface(fill = palette.canvasSurface)
                .padding(24.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = stringResource(checkingTextRes),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }

        HubWebPinState.Failed -> Box(
            modifier = modifier
                .fillMaxSize()
                .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                .background(palette.dangerContainer)
                .padding(24.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                style = spatialBodyStyle(),
                color = palette.dangerAccent,
            )
        }

        HubWebPinState.Verified -> content(expectedPin)
    }
}

/**
 * One-shot same-origin in-memory bootstrap intercepted by [createPinnedHubWebViewClient] so embedded
 * WebViews seed same-origin `localStorage` and navigate via `window.location.replace(targetUrl)` without
 * ever placing credentials in WebView URLs or navigation history.
 */
internal class WebViewBootstrapHandoff(
    val bootstrapUrl: String,
    val targetUrl: String,
    val session: HubWebViewAuth.WebViewAuthSession,
) {
    private val consumed = AtomicBoolean(false)

    internal fun consumeBootstrapHtml(
        isForMainFrame: Boolean,
        method: String?,
        requestedUrl: String?,
        allowedHubUrl: String,
    ): String? {
        if (!isForMainFrame || !method.equals("GET", ignoreCase = true)) return null
        if (requestedUrl != bootstrapUrl) return null
        if (!HubScreenPage.isSameHubOrigin(bootstrapUrl, allowedHubUrl) ||
            !HubScreenPage.isSameHubOrigin(targetUrl, allowedHubUrl)
        ) return null
        if (!consumed.compareAndSet(false, true)) return null
        return HubWebViewAuth.buildBootstrapHtml(targetUrl, session)
    }

    fun interceptIfMatching(request: WebResourceRequest, allowedHubUrl: String): WebResourceResponse? {
        val html = consumeBootstrapHtml(
            isForMainFrame = request.isForMainFrame,
            method = request.method,
            requestedUrl = request.url?.toString(),
            allowedHubUrl = allowedHubUrl,
        ) ?: return null
        val headers = mapOf(
            "Cache-Control" to "no-store, no-cache, must-revalidate",
            "Pragma" to "no-cache",
            "Referrer-Policy" to "no-referrer",
        )
        return WebResourceResponse(
            "text/html",
            "utf-8",
            200,
            "OK",
            headers,
            ByteArrayInputStream(html.toByteArray(Charsets.UTF_8)),
        )
    }

    companion object {
        fun create(
            hubUrl: String,
            targetUrl: String,
            session: HubWebViewAuth.WebViewAuthSession,
        ): WebViewBootstrapHandoff? {
            if (!HubScreenPage.isSameHubOrigin(targetUrl, hubUrl)) return null
            val nonce = UUID.randomUUID().toString()
            val bootstrap = HubScreenPage.bootstrapUrl(hubUrl, nonce) ?: return null
            return WebViewBootstrapHandoff(bootstrapUrl = bootstrap, targetUrl = targetUrl, session = session)
        }
    }
}

/**
 * Shared origin-locked + SPKI-pinned WebViewClient for both [HubParityWebPane] and [RemoteScreenWindow].
 */
internal fun createPinnedHubWebViewClient(
    allowedHubUrl: String,
    hubFingerprint: String?,
    bootstrap: WebViewBootstrapHandoff? = null,
    onPageFinishedCallback: (WebView, String?) -> Unit = { _, _ -> },
): WebViewClient = object : WebViewClient() {
    override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest): WebResourceResponse? =
        bootstrap?.interceptIfMatching(request, allowedHubUrl) ?: super.shouldInterceptRequest(view, request)

    override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
        val targetUrl = request.url?.toString()
        // Strictly restrict navigations to the paired hub origin so credentials never escape the hub.
        return !HubScreenPage.isSameHubOrigin(targetUrl, allowedHubUrl)
    }

    override fun onPageFinished(view: WebView, url: String?) {
        super.onPageFinished(view, url)
        onPageFinishedCallback(view, url)
    }

    override fun onReceivedSslError(view: WebView, handler: SslErrorHandler, error: SslError) {
        val cert = error.certificate?.x509Certificate
        val pinned = cert != null && HubTlsPin.matchesSpki(cert.publicKey.encoded, hubFingerprint)
        if (pinned) {
            handler.proceed()
        } else {
            handler.cancel()
        }
    }
}

/**
 * Seamless authenticated Full-Parity Embedded Hub View for long-tail main-branch pages
 * (Inbox, Todos, Knowledge Base, Token Usage, Machines/Files, Extensions, and full Hub Settings).
 */
@Composable
fun HubParityWebPane(
    destination: HubWebDestination,
    state: SpatialUiState,
    onOpenConnectionSettings: () -> Unit,
    onOpenNativeView: (() -> Unit)? = null,
    prepareWebViewSession: suspend (hubUrl: String, fallbackToken: String, forceRefresh: Boolean) -> HubWebViewAuth.WebViewAuthSession? =
        { _, token, _ -> HubWebViewAuth.WebViewAuthSession(token = token, tokenId = null, isDedicatedWebToken = false) },
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val access = state.hubWebAccess
    if (access == null) {
        OfflineHubParityCard(
            onOpenConnectionSettings = onOpenConnectionSettings,
            modifier = modifier,
        )
        return
    }

    var reloadNonce by remember(destination) { mutableIntStateOf(0) }
    var loadProgress by remember(destination) { mutableIntStateOf(0) }
    var canGoBack by remember(destination) { mutableStateOf(false) }
    var webViewRef by remember { mutableStateOf<WebView?>(null) }

    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(start = 20.dp, end = 20.dp, bottom = 20.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (destination == HubWebDestination.TokenUsage) {
            TokenUsageSummaryStrip(usage = state.hubParity.tokenUsage)
        } else if (destination == HubWebDestination.Inbox) {
            InboxSummaryStrip(items = state.hubParity.inboxItems)
        }

        Row(
            modifier = Modifier
                .fillMaxWidth()
                .adaptiveGlassSurface(
                    fill = palette.floatingGlass,
                    rim = palette.rimLight,
                    radius = SpatialTokens.ControlRadius,
                )
                .padding(horizontal = 12.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (canGoBack) {
                SpatialSecondaryIconButton(
                    onClick = { webViewRef?.goBack() },
                    modifier = Modifier.spatialCompactHitTarget(),
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_back),
                        contentDescription = stringResource(R.string.spacepro_web_back),
                        modifier = Modifier.size(20.dp),
                    )
                }
            }
            SpatialLeadingIcon(
                drawableRes = hubWebDestinationIconRes(destination),
                tint = PicoTheme.colorScheme.labelSecondary,
            )
            Text(
                text = stringResource(hubWebDestinationTitleRes(destination)),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            StatusDot(
                color = palette.unreadDot,
                size = 8.dp,
            )
            if (onOpenNativeView != null) {
                Button(
                    onClick = onOpenNativeView,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_workbench_native_view),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
            SpatialSecondaryIconButton(
                onClick = { reloadNonce++ },
                modifier = Modifier.spatialCompactHitTarget(),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_refresh),
                    contentDescription = stringResource(R.string.spacepro_web_reload),
                    modifier = Modifier.size(20.dp),
                )
            }
        }

        val reduceMotion = LocalSpatialReduceMotion.current
        AnimatedVisibility(
            visible = loadProgress in 1..99,
            enter = SpatialMotion.fadeEnter(reduceMotion),
            exit = SpatialMotion.fadeExit(reduceMotion),
        ) {
            LinearProgressIndicator(
                progress = { loadProgress / 100f },
                modifier = Modifier
                    .fillMaxWidth()
                    .height(3.dp)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius)),
            )
        }

        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .readingSurface(fill = palette.canvasSurface),
        ) {
            VerifiedHubParityWebView(
                access = access,
                routePath = destination.routePath,
                reloadNonce = reloadNonce,
                prepareWebViewSession = prepareWebViewSession,
                onProgressChanged = { loadProgress = it },
                onNavigationStateChanged = { webView, back ->
                    webViewRef = webView
                    canGoBack = back
                },
                modifier = Modifier.fillMaxSize(),
            )
        }
    }
}

@Composable
private fun InboxSummaryStrip(items: List<InboxItemSummary>) {
    val palette = LocalSpatialPalette.current
    val notable = remember(items) {
        items.filter { item ->
            (!item.done && !item.linkedStatusLine.isNullOrBlank()) ||
                item.threadState != null ||
                item.now == "done_superseded" ||
                item.doneBy == "superseded" ||
                item.now == "done_aged_out" ||
                item.doneBy == "aged_out"
        }.take(3)
    }
    if (notable.isEmpty()) return
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .padding(horizontal = SpatialTokens.GapRelaxed, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
    ) {
        Text(
            text = stringResource(R.string.spacepro_inbox_projection_heading),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelTertiary,
            maxLines = 1,
        )
        notable.forEach { item ->
            InboxProjectionSummaryRow(item = item)
        }
    }
}

@Composable
private fun InboxProjectionSummaryRow(item: InboxItemSummary) {
    val palette = LocalSpatialPalette.current
    val progressColor = when (item.linkedProgressState) {
        "waiting_on_you" -> palette.needsYouText
        "stuck" -> palette.dangerAccent
        "done_for_review" -> palette.positiveText
        "working" -> palette.workingText
        else -> PicoTheme.colorScheme.labelSecondary
    }
    val superseded = item.now == "done_superseded" || item.doneBy == "superseded"
    val agedOut = item.now == "done_aged_out" || item.doneBy == "aged_out"
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset / 2),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
        ) {
            Text(
                text = item.title,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            when (item.threadState) {
                "merged" -> InboxSummaryBadge(
                    label = stringResource(R.string.spacepro_inbox_thread_merged),
                    accent = palette.positiveText,
                )
                "closed" -> InboxSummaryBadge(
                    label = stringResource(R.string.spacepro_inbox_thread_closed),
                    accent = PicoTheme.colorScheme.labelSecondary,
                )
            }
            if (superseded) {
                InboxSummaryBadge(
                    label = stringResource(R.string.spacepro_inbox_done_superseded),
                    accent = PicoTheme.colorScheme.labelTertiary,
                )
            } else if (agedOut) {
                InboxSummaryBadge(
                    label = stringResource(R.string.spacepro_inbox_done_aged_out),
                    accent = PicoTheme.colorScheme.labelTertiary,
                )
            }
        }
        if (!item.done && !item.linkedStatusLine.isNullOrBlank()) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
            ) {
                StatusDot(color = progressColor, size = SpatialTokens.ComposerInset)
                Text(
                    text = item.linkedStatusLine,
                    style = spatialMetaStyle(),
                    color = progressColor,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                item.linkedLeaderName?.let { leader ->
                    InboxSummaryBadge(
                        label = leader,
                        accent = palette.accent,
                        modifier = Modifier.widthIn(max = SpatialTokens.SummaryBadgeMaxWidth),
                    )
                }
            }
        }
    }
}

@Composable
private fun InboxSummaryBadge(
    label: String,
    accent: androidx.compose.ui.graphics.Color,
    modifier: Modifier = Modifier,
) {
    Box(
        modifier = modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(accent.copy(alpha = 0.16f))
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.ComposerInset / 2),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = accent,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun TokenUsageSummaryStrip(usage: TokenUsageSummary) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .padding(horizontal = 20.dp, vertical = 14.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(24.dp),
    ) {
        UsageMetricPill(
            label = stringResource(R.string.spacepro_web_token_today),
            value = formatCompactTokens(usage.todayTokens),
            accent = palette.unreadText,
        )
        UsageMetricPill(
            label = stringResource(R.string.spacepro_web_token_7d),
            value = formatCompactTokens(usage.last7DaysTokens),
            accent = palette.needsYouText,
        )
        UsageMetricPill(
            label = stringResource(R.string.spacepro_web_token_30d),
            value = formatCompactTokens(usage.last30DaysTokens),
            accent = PicoTheme.colorScheme.labelSecondary,
        )
        Spacer(modifier = Modifier.weight(1f))
        if (usage.recentDays.isNotEmpty()) {
            val bars = usage.recentDays.takeLast(14)
            val maxTokens = (bars.maxOfOrNull { it.total } ?: 1L).coerceAtLeast(1L)
            Row(
                modifier = Modifier.height(38.dp),
                verticalAlignment = Alignment.Bottom,
                horizontalArrangement = Arrangement.spacedBy(5.dp),
            ) {
                bars.forEach { day ->
                    val total = day.total
                    val frac = (total.toFloat() / maxTokens.toFloat()).coerceIn(0.14f, 1f)
                    Box(
                        modifier = Modifier
                            .width(8.dp)
                            .fillMaxHeight(frac)
                            .clip(RoundedCornerShape(4.dp))
                            .background(
                                if (total > 0L) palette.unreadDot.copy(alpha = 0.45f + 0.55f * frac)
                                else palette.controlFill,
                            ),
                    )
                }
            }
        }
    }
}

@Composable
private fun UsageMetricPill(
    label: String,
    value: String,
    accent: androidx.compose.ui.graphics.Color,
) {
    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelTertiary,
            maxLines = 1,
        )
        Text(
            text = value,
            style = spatialTitleStyle(),
            color = accent,
            maxLines = 1,
        )
    }
}

@Composable
private fun OfflineHubParityCard(
    onOpenConnectionSettings: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = modifier.fillMaxSize().padding(32.dp),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = 520.dp)
                .readingSurface(fill = palette.cardSurface, radius = SpatialTokens.WindowRadius)
                .padding(32.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(
                text = stringResource(R.string.spacepro_web_offline_title),
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Text(
                text = stringResource(R.string.spacepro_web_offline_desc),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            Button(
                onClick = onOpenConnectionSettings,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_settings_connection),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

@SuppressLint("SetJavaScriptEnabled")
@Composable
private fun VerifiedHubParityWebView(
    access: HubWebAccess,
    routePath: String,
    reloadNonce: Int,
    prepareWebViewSession: suspend (hubUrl: String, fallbackToken: String, forceRefresh: Boolean) -> HubWebViewAuth.WebViewAuthSession?,
    onProgressChanged: (Int) -> Unit,
    onNavigationStateChanged: (WebView, Boolean) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val hubUrl = access.hubUrl
    val currentHubUrl by rememberUpdatedState(hubUrl)
    val currentOnProgress by rememberUpdatedState(onProgressChanged)
    val currentOnNav by rememberUpdatedState(onNavigationStateChanged)
    val currentPrepareSession by rememberUpdatedState(prepareWebViewSession)

    PinnedHubTlsGate(
        hubUrl = hubUrl,
        hubFingerprint = access.hubFingerprint,
        systemTrusted = access.systemTrusted,
        reloadNonce = reloadNonce,
        checkingTextRes = R.string.spacepro_web_loading,
        modifier = modifier,
    ) { expectedPin ->
        val targetUrl = remember(access, routePath) {
            SpatialAppController.buildAuthenticatedWebUrl(access, routePath)?.let { url ->
                Uri.parse(url).buildUpon().appendQueryParameter("spatial", "1").build().toString()
            }
        }
        if (targetUrl == null) {
            Box(
                modifier = modifier
                    .fillMaxSize()
                    .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                    .background(palette.dangerContainer)
                    .padding(24.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                    style = spatialBodyStyle(),
                    color = palette.dangerAccent,
                )
            }
            return@PinnedHubTlsGate
        }
        var handoff by remember(targetUrl, access, reloadNonce) { mutableStateOf<WebViewBootstrapHandoff?>(null) }
        var handoffFailed by remember(targetUrl, access, reloadNonce) { mutableStateOf(false) }
        LaunchedEffect(targetUrl, access, reloadNonce) {
            handoff = null
            handoffFailed = false
            val session = withContext(Dispatchers.IO) {
                currentPrepareSession(hubUrl, access.bearerToken, reloadNonce > 0)
            }
            val created = session?.let { WebViewBootstrapHandoff.create(hubUrl, targetUrl, it) }
            if (created == null) {
                handoffFailed = true
            } else {
                handoff = created
            }
        }
        val activeHandoff = handoff
        if (handoffFailed) {
            Box(
                modifier = modifier
                    .fillMaxSize()
                    .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                    .background(palette.dangerContainer)
                    .padding(24.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                    style = spatialBodyStyle(),
                    color = palette.dangerAccent,
                )
            }
            return@PinnedHubTlsGate
        }
        if (activeHandoff == null) {
            Box(
                modifier = modifier
                    .fillMaxSize()
                    .readingSurface(fill = palette.canvasSurface)
                    .padding(24.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_web_loading),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            return@PinnedHubTlsGate
        }
        val loadKey = "${activeHandoff.bootstrapUrl}::$targetUrl::$reloadNonce"
        val bgArgb = palette.webViewBackgroundArgb
        AndroidView(
            modifier = modifier.clip(RoundedCornerShape(SpatialTokens.CardRadius)),
            factory = { context ->
                val cornerRadiusPx = SpatialTokens.CardRadius.value * context.resources.displayMetrics.density
                SpatialVisibleWebView(context).apply {
                    setBackgroundColor(bgArgb)
                    applyRoundedOutline(cornerRadiusPx)
                    settings.javaScriptEnabled = true
                    settings.domStorageEnabled = true
                    settings.mediaPlaybackRequiresUserGesture = false
                    webChromeClient = object : WebChromeClient() {
                        override fun onProgressChanged(view: WebView?, newProgress: Int) {
                            currentOnProgress(newProgress)
                        }

                        override fun onPermissionRequest(request: PermissionRequest?) {
                            val req = request ?: return
                            val origin = req.origin?.toString()
                            // Read latest hubUrl via rememberUpdatedState so hub switches never validate against a stale origin.
                            val trustedOrigin = origin != null && HubScreenPage.isSameHubOrigin(origin, currentHubUrl)
                            if (trustedOrigin) {
                                val allowed = req.resources.filter {
                                    it == PermissionRequest.RESOURCE_AUDIO_CAPTURE ||
                                        it == PermissionRequest.RESOURCE_VIDEO_CAPTURE
                                }.toTypedArray()
                                if (allowed.isNotEmpty()) req.grant(allowed) else req.deny()
                            } else {
                                req.deny()
                            }
                        }
                    }
                    webViewClient = createPinnedHubWebViewClient(
                        allowedHubUrl = hubUrl,
                        hubFingerprint = expectedPin,
                        bootstrap = activeHandoff,
                        onPageFinishedCallback = { view, _ -> currentOnNav(view, view.canGoBack()) },
                    )
                    tag = loadKey
                    loadUrl(activeHandoff.bootstrapUrl)
                    onResume()
                    resumeTimers()
                }
            },
            update = { webView ->
                webView.setBackgroundColor(bgArgb)
                if (webView.tag != loadKey) {
                    webView.webViewClient = createPinnedHubWebViewClient(
                        allowedHubUrl = hubUrl,
                        hubFingerprint = expectedPin,
                        bootstrap = activeHandoff,
                        onPageFinishedCallback = { view, _ -> currentOnNav(view, view.canGoBack()) },
                    )
                    webView.tag = loadKey
                    webView.loadUrl(activeHandoff.bootstrapUrl)
                }
            },
            onRelease = { webView ->
                webView.onPause()
                webView.stopLoading()
                webView.loadUrl("about:blank")
                webView.destroy()
            },
        )
    }
}

/**
 * Clips hardware-layered Android WebViews cleanly to rounded spatial corners so square WebView edges
 * never bleed past Cloud Crystal cards.
 */
internal fun View.applyRoundedOutline(radiusPx: Float) {
    outlineProvider = object : ViewOutlineProvider() {
        override fun getOutline(view: View, outline: Outline) {
            outline.setRoundRect(0, 0, view.width, view.height, radiusPx)
        }
    }
    clipToOutline = true
}

/**
 * PICO OS 6 `SpatialLaunchActivity` keeps the host `DecorView` at `View.INVISIBLE`, causing stock
 * Android `WebView` (`AwContents`) to stay `document.visibilityState == "hidden"` at 0 FPS.
 * Reporting `View.VISIBLE` and enforcing hardware-accelerated layers keeps embedded Hub views
 * and Remote Screen streams rendering smoothly inside spatial windows.
 */
internal class SpatialVisibleWebView(context: Context) : WebView(context) {
    init {
        try {
            enableSlowWholeDocumentDraw()
        } catch (_: Throwable) {
            // Best-effort for Chromium draw outside standard DecorView visibility.
        }
        layoutParams = ViewGroup.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.MATCH_PARENT,
        )
        setLayerType(View.LAYER_TYPE_HARDWARE, null)
    }

    override fun getWindowVisibility(): Int = View.VISIBLE

    override fun isShown(): Boolean = visibility == View.VISIBLE

    override fun onWindowVisibilityChanged(visibility: Int) {
        super.onWindowVisibilityChanged(View.VISIBLE)
        ensureSpatialVisible()
    }

    override fun dispatchWindowVisibilityChanged(visibility: Int) {
        super.dispatchWindowVisibilityChanged(View.VISIBLE)
    }

    override fun onVisibilityChanged(changedView: View, visibility: Int) {
        super.onVisibilityChanged(changedView, View.VISIBLE)
        ensureSpatialVisible()
    }

    override fun onVisibilityAggregated(isVisible: Boolean) {
        super.onVisibilityAggregated(true)
        ensureSpatialVisible()
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        ensureSpatialVisible()
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        if (w > 0 && h > 0) {
            ensureSpatialVisible()
        }
    }

    private fun ensureSpatialVisible() {
        onResume()
        resumeTimers()
        invalidate()
    }
}
