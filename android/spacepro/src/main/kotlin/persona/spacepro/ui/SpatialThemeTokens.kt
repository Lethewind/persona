package persona.spacepro.ui

import android.database.ContentObserver
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.core.AnimationSpec
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.snap
import androidx.compose.animation.core.spring
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandHorizontally
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.animation.shrinkHorizontally
import androidx.compose.animation.shrinkVertically
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pico.spatial.ui.design.ColorScheme
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.IconButton
import com.pico.spatial.ui.design.IconButtonDefaults
import com.pico.spatial.ui.design.LocalContentColor
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.defaultColorScheme
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.platform.HandController
import com.pico.spatial.ui.platform.HandControllerHapticType
import com.pico.spatial.ui.platform.LocalAudioEffectPlayer
import com.pico.spatial.ui.platform.LocalHandControllerHaptic
import com.pico.spatial.ui.platform.SpatialSoundEffect
import persona.core.contracts.AgentState
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.state.SpatialTypographyScale

/**
 * Spatial ergonomics tokens aligned with Persona DESIGN_SYSTEM.md and PICO OS 6 Cloud Crystal:
 * - Hit targets >= 60 dp (>= 56 dp compact) for eye-gaze + pinch comfort at ~1.75 m.
 * - Adjacent interactive spacing >= 16 dp; Approve vs Deny / destructive separation >= 24 dp.
 * - Concentric radii: outer WindowRadius (28 dp) - CardInset (12 dp) = CardRadius (16 dp).
 * - Micro-OLED typography: >= 17 sp Medium+ body, >= 14 sp Medium metadata.
 */
object SpatialTokens {
    val HitMin = 60.dp
    val CompactHitMin = 56.dp
    val GapMin = 16.dp
    val GapCozy = 12.dp
    val GapRelaxed = 20.dp
    val DestructiveGap = 24.dp
    val WindowRadius = 28.dp
    val CardInset = 12.dp
    val CardRadius = 16.dp
    val ControlRadius = 14.dp
    val PillRadius = 999.dp
    val MarkSize = 38.dp
    val ComposerInset = 8.dp
    val ReadingWidth = 780.dp
    val BodyFontSize = 17.sp
    val MetaFontSize = 14.sp
    val Heading5FontSize = 15.sp
    val SubTitleFontSize = 18.sp
    val Heading2FontSize = 20.sp
    val TitleFontSize = 22.sp
    val HeroTitleFontSize = 28.sp
    val NestedListIndent = 16.dp
    val WindowContentInset = 24.dp
    val OrbSlot = 180.dp
    val OrbStage = 160.dp
    val SummaryBadgeMaxWidth = 180.dp
    val PhotoTileMaxWidth = 560.dp
}

/** Calm spatial motion specs matching Apple visionOS & PICO OS 6 spring physics. */
object SpatialMotion {
    val SnappySpring = spring<Float>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessMediumLow,
    )

    private val OrnamentSlideSpring = spring<IntOffset>(
        dampingRatio = Spring.DampingRatioNoBouncy,
        stiffness = Spring.StiffnessMediumLow,
    )

    val OrnamentEnter: EnterTransition =
        fadeIn(animationSpec = tween(durationMillis = 200, easing = FastOutSlowInEasing)) +
            slideInVertically(initialOffsetY = { it / 2 }, animationSpec = OrnamentSlideSpring) +
            scaleIn(initialScale = 0.94f, animationSpec = SnappySpring)

    val OrnamentExit: ExitTransition =
        fadeOut(animationSpec = tween(durationMillis = 160, easing = FastOutSlowInEasing)) +
            slideOutVertically(targetOffsetY = { it / 2 }, animationSpec = OrnamentSlideSpring) +
            scaleOut(targetScale = 0.94f, animationSpec = SnappySpring)

    fun ornamentEnter(reduceMotion: Boolean): EnterTransition =
        if (reduceMotion) EnterTransition.None else OrnamentEnter

    fun ornamentExit(reduceMotion: Boolean): ExitTransition =
        if (reduceMotion) ExitTransition.None else OrnamentExit

    fun fadeEnter(reduceMotion: Boolean, durationMillis: Int = 150): EnterTransition =
        if (reduceMotion) EnterTransition.None else fadeIn(tween(durationMillis))

    fun fadeExit(reduceMotion: Boolean, durationMillis: Int = 120): ExitTransition =
        if (reduceMotion) ExitTransition.None else fadeOut(tween(durationMillis))

    fun sidebarEnter(reduceMotion: Boolean): EnterTransition =
        if (reduceMotion) EnterTransition.None else fadeIn(tween(180)) + expandHorizontally(tween(220))

    fun sidebarExit(reduceMotion: Boolean): ExitTransition =
        if (reduceMotion) ExitTransition.None else fadeOut(tween(150)) + shrinkHorizontally(tween(200))

    fun revealEnter(reduceMotion: Boolean): EnterTransition =
        if (reduceMotion) EnterTransition.None else expandVertically() + fadeIn()

    fun revealExit(reduceMotion: Boolean): ExitTransition =
        if (reduceMotion) ExitTransition.None else shrinkVertically() + fadeOut()

    fun floatSpec(reduceMotion: Boolean): AnimationSpec<Float> =
        if (reduceMotion) snap() else SnappySpring
}

/** Pure JVM helper for Android `Settings.Global.ANIMATOR_DURATION_SCALE` Reduce Motion detection. */
internal fun isSpatialReduceMotionEnabled(animatorDurationScale: Float): Boolean =
    animatorDurationScale.isFinite() && animatorDurationScale <= 0f

private fun readSpatialReduceMotion(context: android.content.Context): Boolean {
    val scale = runCatching {
        Settings.Global.getFloat(
            context.contentResolver,
            Settings.Global.ANIMATOR_DURATION_SCALE,
            1f,
        )
    }.getOrDefault(1f)
    return isSpatialReduceMotionEnabled(scale)
}

fun Modifier.spatialHitTarget(): Modifier =
    defaultMinSize(minWidth = SpatialTokens.HitMin, minHeight = SpatialTokens.HitMin)

fun Modifier.spatialCompactHitTarget(): Modifier =
    defaultMinSize(minWidth = SpatialTokens.CompactHitMin, minHeight = SpatialTokens.CompactHitMin)

fun Modifier.spatialIconTarget(): Modifier =
    size(SpatialTokens.HitMin)

/** Legacy reflection constants retained for `SpaceProGlassTest` specular-fade geometry invariants. */
internal enum class SpatialGlass(val fill: Color, val reflection: Float, val elevation: Dp) {
    Window(Color(0xC7E9EEF1), .76f, 0.dp),
    Sidebar(Color(0xB9EAF0F2), .64f, 0.dp),
    Control(Color(0xDCE9EEF0), .75f, 0.dp),
    Floating(Color(0xEAEDF2F3), .96f, 4.dp),
}

/** Diagonal specular reflection vector keeping the lower edge clean on tall and wide panels. */
internal fun reflectionEnd(size: Size): Offset {
    val x = .55f / size.width
    val y = 1f / size.height
    val lengthSquared = x * x + y * y
    return Offset(x / lengthSquared, y / lengthSquared)
}

internal const val ReflectionFade = .82f

/**
 * Single-layer Cloud Crystal glass surface: translucent tint + directional 138° specular rim
 * without nested opaque slabs (`CE-001`).
 */
internal fun Modifier.adaptiveGlassSurface(
    fill: Color,
    rim: Color,
    radius: Dp = SpatialTokens.CardRadius,
    elevation: Dp = 0.dp,
): Modifier {
    val shape = RoundedCornerShape(radius)
    val lifted = if (elevation > 0.dp) shadow(
        elevation = elevation,
        shape = shape,
        clip = false,
        ambientColor = Color(0x33161E26),
        spotColor = Color(0x38161E26),
    ) else this
    return lifted.clip(shape).background(fill).drawWithCache {
        val stroke = 1.25.dp.toPx().coerceAtMost(size.minDimension)
        if (stroke <= 0f) return@drawWithCache onDrawBehind {}
        val radiusPx = radius.toPx().coerceAtMost(size.minDimension / 2f)
        val inset = stroke / 2f
        val lightEnd = reflectionEnd(size)
        val edge = Brush.linearGradient(
            0f to rim,
            0.34f to rim.copy(alpha = rim.alpha * 0.62f),
            ReflectionFade to rim.copy(alpha = 0f),
            start = Offset.Zero,
            end = lightEnd,
        )
        val wash = Brush.linearGradient(
            colors = listOf(rim.copy(alpha = rim.alpha * 0.15f), Color.Transparent),
            start = Offset.Zero,
            end = lightEnd * 0.55f,
        )
        onDrawBehind {
            drawRect(wash)
            drawRoundRect(
                brush = edge,
                topLeft = Offset(inset, inset),
                size = Size(size.width - stroke, size.height - stroke),
                cornerRadius = CornerRadius((radiusPx - inset).coerceAtLeast(0f)),
                style = Stroke(stroke),
            )
        }
    }
}

internal fun Modifier.readingSurface(fill: Color, radius: Dp = SpatialTokens.CardRadius): Modifier =
    clip(RoundedCornerShape(radius)).background(fill)

/**
 * Canonical Persona Light / Dark spatial palette derived directly from `docs/design/DESIGN_SYSTEM.md`,
 * `spec/tokens/color.status.json`, and `HomeTokens.kt`:
 * - Agent states: Needs You = Blue (`#007AFF`/`#0A84FF`), Working = Amber (`#E8890C`/`#FFB224`),
 *   Unread = Green (`#30A46C`/`#4CC38A`), Error/Danger = Red (`#D93A3A`/`#FF5F57`).
 * - Chat surfaces: User bubble `#E3EDFD`/`#1C2F47`, Persona surface `#F0F0F3`/`#2A2A2E`,
 *   Drawer `#F9F9F9`/`#171717`, Composer `#FFFFFF`/`#1F1F21` adapted for single-layer Cloud Crystal glass.
 */
data class SpatialPalette(
    val isDark: Boolean,
    val windowGlass: Color,
    val sidebarGlass: Color,
    val canvasSurface: Color,
    val cardSurface: Color,
    val floatingGlass: Color,
    val readingInset: Color,
    val selectedSurface: Color,
    val userBubbleSurface: Color,
    val assistantCardSurface: Color,
    val controlFill: Color,
    val accent: Color,
    val accentFill: Color,
    val onAccent: Color,
    val strongAccentInk: Color,
    val needsYouDot: Color,
    val needsYouText: Color,
    val workingDot: Color,
    val workingText: Color,
    val unreadDot: Color,
    val unreadText: Color,
    val positiveText: Color,
    val cautionContainer: Color,
    val cautionText: Color,
    val dangerAccent: Color,
    val onDangerAccent: Color,
    val dangerContainer: Color,
    val primaryInk: Color,
    val secondaryInk: Color,
    val tertiaryInk: Color,
    val rimLight: Color,
    val subtleBorder: Color,
    val codeCardBg: Color,
    val codeHeaderBg: Color,
    val codeHeaderInk: Color,
    val codeInk: Color,
    val inlineCodeBg: Color,
    val inlineCodeInk: Color,
    val quoteBg: Color,
    val terminalSurface: Color,
    val terminalText: Color,
    val terminalPrompt: Color,
    val webViewBackgroundArgb: Int,
    val picoColorScheme: ColorScheme,
)

object SpatialPalettes {
    /** Canonical Persona Light palette adapted for calm Cloud Crystal spatial glass. */
    val Light = SpatialPalette(
        isDark = false,
        windowGlass = Color(0x9EEEF2F6),
        sidebarGlass = Color(0x70F4F6F8),
        canvasSurface = Color(0xD6F9FAFB),
        cardSurface = Color(0xD9F0F2F5),
        floatingGlass = Color(0xEBFFFFFF),
        readingInset = Color(0xE0F0F0F3),
        selectedSurface = Color(0xF5FFFFFF),
        userBubbleSurface = Color(0xEBE3EDFD),
        assistantCardSurface = Color(0x00FFFFFF),
        controlFill = Color(0xDCE6E9EE),
        accent = Color(0xFF007AFF),
        accentFill = Color(0xFF0056B8),
        onAccent = Color.White,
        strongAccentInk = Color(0xFF0051A8),
        needsYouDot = Color(0xFF007AFF),
        needsYouText = Color(0xFF0064C8),
        workingDot = Color(0xFFE8890C),
        workingText = Color(0xFF8A4A00),
        unreadDot = Color(0xFF30A46C),
        unreadText = Color(0xFF15693F),
        positiveText = Color(0xFF166B2F),
        cautionContainer = Color(0xF5FFF5E3),
        cautionText = Color(0xFF964F00),
        dangerAccent = Color(0xFFB81D18),
        onDangerAccent = Color.White,
        dangerContainer = Color(0xF5FFEEEE),
        primaryInk = Color(0xFF0D0D0D),
        secondaryInk = Color(0xFF454A52),
        tertiaryInk = Color(0xFF636366),
        rimLight = Color(0xB8FFFFFF),
        subtleBorder = Color(0x220D0D0D),
        codeCardBg = Color(0xEBF0F0F3),
        codeHeaderBg = Color(0xE0E6E7EB),
        codeHeaderInk = Color(0xFF454A52),
        codeInk = Color(0xFF1A1D21),
        inlineCodeBg = Color(0x1E0064C8),
        inlineCodeInk = Color(0xFF0051A8),
        quoteBg = Color(0x14007AFF),
        terminalSurface = Color(0xEBF0F0F3),
        terminalText = Color(0xFF1A1D21),
        terminalPrompt = Color(0xFF1D7A4C),
        webViewBackgroundArgb = 0xFFF9FAFB.toInt(),
        picoColorScheme = spatialWindowColors,
    )

    /** Canonical Persona Dark palette adapted for low-glare dark Cloud Crystal glass. */
    val Dark = SpatialPalette(
        isDark = true,
        windowGlass = Color(0xC7171717),
        sidebarGlass = Color(0x961C1C1E),
        canvasSurface = Color(0xD91F1F21),
        cardSurface = Color(0xCC2A2A2E),
        floatingGlass = Color(0xEB262629),
        readingInset = Color(0xD92A2A2E),
        selectedSurface = Color(0xE03A3A3C),
        userBubbleSurface = Color(0xE61C2F47),
        assistantCardSurface = Color(0x00000000),
        controlFill = Color(0xD9333336),
        accent = Color(0xFF0A84FF),
        accentFill = Color(0xFF0A54B8),
        onAccent = Color.White,
        strongAccentInk = Color(0xFF6BB5FF),
        needsYouDot = Color(0xFF0A84FF),
        needsYouText = Color(0xFF409CFF),
        workingDot = Color(0xFFFFB224),
        workingText = Color(0xFFFFB224),
        unreadDot = Color(0xFF4CC38A),
        unreadText = Color(0xFF4CC38A),
        positiveText = Color(0xFF30D158),
        cautionContainer = Color(0xEB36250B),
        cautionText = Color(0xFFFFC24D),
        dangerAccent = Color(0xFFFF8A82),
        onDangerAccent = Color(0xFF1A0708),
        dangerContainer = Color(0xEB3B1818),
        primaryInk = Color(0xFFF2F2F2),
        secondaryInk = Color(0xFFC8CCD2),
        tertiaryInk = Color(0xFF989DA6),
        rimLight = Color(0x47FFFFFF),
        subtleBorder = Color(0x2EFFFFFF),
        codeCardBg = Color(0xEB151517),
        codeHeaderBg = Color(0xEB202024),
        codeHeaderInk = Color(0xFFAEAEB2),
        codeInk = Color(0xFFEBEBF0),
        inlineCodeBg = Color(0x33409CFF),
        inlineCodeInk = Color(0xFF8CC8FF),
        quoteBg = Color(0x240A84FF),
        terminalSurface = Color(0xEB141416),
        terminalText = Color(0xFFEBEBF0),
        terminalPrompt = Color(0xFF4CC38A),
        webViewBackgroundArgb = 0xFF1F1F21.toInt(),
        picoColorScheme = defaultColorScheme(
            labelPrimary = Color(0xFFF2F2F2),
            labelSecondary = Color(0xFFC8CCD2),
            labelTertiary = Color(0xFF989DA6),
            labelQuaternary = Color(0xFF6E727A),
            labelPrimaryLight = Color.White,
            fillPrimary = Color(0xFF0A84FF),
            fillSecondary = Color(0x26FFFFFF),
            fillTertiary = Color(0x16FFFFFF),
            dividerLine = Color(0x28FFFFFF),
        ),
    )

    fun resolve(appearance: SpatialAppearance, systemDark: Boolean): SpatialPalette = when (appearance) {
        SpatialAppearance.System -> if (systemDark) Dark else Light
        SpatialAppearance.Light -> Light
        SpatialAppearance.Dark -> Dark
    }

    /**
     * Unselected foreground ink for PICO OS system-rendered floating chrome (such as `TabBar`),
     * whose translucent glass pill always follows OS dark mode rather than in-app [SpatialAppearance].
     */
    fun systemChromeInk(systemDark: Boolean): Color =
        if (systemDark) Dark.primaryInk else Color(0xFF1A1C20)
}

/** Calibrated ANSI-16 terminal palette tokens centralized alongside [SpatialPalettes]. */
internal object SpatialTerminalAnsiTokens {
    val Dark = longArrayOf(
        0xFF1F2329, // 0 Black
        0xFFFF6B6B, // 1 Red
        0xFF4CC38A, // 2 Green
        0xFFFFB224, // 3 Yellow
        0xFF4DA3FF, // 4 Blue
        0xFFD28CFF, // 5 Magenta
        0xFF56D4DD, // 6 Cyan
        0xFFE6E9EE, // 7 White
        0xFF7D8590, // 8 Bright Black (Gray)
        0xFFFF8A80, // 9 Bright Red
        0xFF6FE3A8, // 10 Bright Green
        0xFFFFD166, // 11 Bright Yellow
        0xFF79B8FF, // 12 Bright Blue
        0xFFE2AEFF, // 13 Bright Magenta
        0xFF7CE8F0, // 14 Bright Cyan
        0xFFFFFFFF, // 15 Bright White
    )

    val Light = longArrayOf(
        0xFF1A1D21, // 0 Black
        0xFFC62828, // 1 Red
        0xFF1B7A43, // 2 Green
        0xFF9A5B00, // 3 Yellow
        0xFF005CC5, // 4 Blue
        0xFF7B2CBF, // 5 Magenta
        0xFF006F7A, // 6 Cyan
        0xFF4A5058, // 7 White (muted slate on light card)
        0xFF6A737D, // 8 Bright Black
        0xFFD32F2F, // 9 Bright Red
        0xFF22863A, // 10 Bright Green
        0xFFB06500, // 11 Bright Yellow
        0xFF0366D6, // 12 Bright Blue
        0xFF8B35C9, // 13 Bright Magenta
        0xFF00838F, // 14 Bright Cyan
        0xFF24292E, // 15 Bright White (ink contrast on light surface)
    )

    fun forTheme(isDark: Boolean): LongArray = if (isDark) Dark else Light
}

val LocalSpatialPalette = staticCompositionLocalOf { SpatialPalettes.Light }

/** Reflects system Reduce Motion (`Settings.Global.ANIMATOR_DURATION_SCALE == 0f`) across all spatial windows. */
val LocalSpatialReduceMotion = staticCompositionLocalOf { false }

/** Persisted Micro-OLED reading comfort scale (`Compact` / `Standard` / `Comfortable`) across all 5 windows. */
val LocalSpatialTypographyScale = staticCompositionLocalOf { SpatialTypographyScale.Standard }

/**
 * Single theme + locale root shared by all 5 Space Pro WindowContainers in `Main.kt`.
 * Wraps `LocalContext` with `SpatialLocale.wrapContext` (preserving the host `Activity` chain for `SpatialView`)
 * and resolves Persona's Light/Dark Cloud Crystal palette from [appearance] + system dark theme.
 */
@Composable
fun SpatialWindowTheme(
    appearance: SpatialAppearance,
    languageTag: String = "",
    typographyScale: SpatialTypographyScale = SpatialTypographyScale.Standard,
    content: @Composable () -> Unit,
) {
    val systemDark = isSystemInDarkTheme()
    val palette = remember(appearance, systemDark) { SpatialPalettes.resolve(appearance, systemDark) }
    val baseContext = LocalContext.current
    val baseConfig = LocalConfiguration.current
    var reduceMotion by remember(baseContext) {
        mutableStateOf(readSpatialReduceMotion(baseContext))
    }
    DisposableEffect(baseContext) {
        reduceMotion = readSpatialReduceMotion(baseContext)
        val resolver = baseContext.contentResolver
        val uri = Settings.Global.getUriFor(Settings.Global.ANIMATOR_DURATION_SCALE)
        val observer = object : ContentObserver(Handler(Looper.getMainLooper())) {
            override fun onChange(selfChange: Boolean) {
                reduceMotion = readSpatialReduceMotion(baseContext)
            }
        }
        val registered = runCatching {
            if (uri != null) {
                resolver.registerContentObserver(uri, false, observer)
                true
            } else {
                false
            }
        }.getOrDefault(false)
        onDispose {
            if (registered) {
                val _ = runCatching { resolver.unregisterContentObserver(observer) }
            }
        }
    }
    val localizedContext = remember(baseContext, baseConfig, languageTag) {
        SpatialLocale.wrapContext(baseContext, languageTag, baseConfig)
    }
    CompositionLocalProvider(
        LocalContext provides localizedContext,
        LocalConfiguration provides localizedContext.resources.configuration,
        LocalSpatialPalette provides palette,
        LocalSpatialReduceMotion provides reduceMotion,
        LocalSpatialTypographyScale provides typographyScale,
    ) {
        PicoTheme(colorScheme = palette.picoColorScheme) {
            CompositionLocalProvider(LocalContentColor provides palette.primaryInk) {
                content()
            }
        }
    }
}

/** Hardware-keyboard focus ring; PICO owns eye-gaze hover independently. */
@Composable
internal fun Modifier.spatialControlFocus(radius: Dp = SpatialTokens.ControlRadius): Modifier {
    val palette = LocalSpatialPalette.current
    var focused by remember { mutableStateOf(false) }
    return onFocusChanged { focused = it.isFocused }
        .then(if (focused) Modifier.border(2.dp, palette.accent, RoundedCornerShape(radius)) else Modifier)
}

/**
 * Hardware-keyboard focus ring paired with Light-mode gaze hover.
 * PICO OS 6's `spatialHoverEffect()` renders a light gray scrim over dark glass, so Dark Cloud Crystal
 * keeps crisp focus framing without gray wash-out.
 */
@Composable
internal fun Modifier.spatialAdaptiveHover(radius: Dp = SpatialTokens.ControlRadius): Modifier {
    val palette = LocalSpatialPalette.current
    return spatialControlFocus(radius).then(if (palette.isDark) Modifier else Modifier.spatialHoverEffect())
}

@Composable
internal fun SpatialSecondaryIconButton(
    onClick: () -> Unit,
    modifier: Modifier,
    enabled: Boolean = true,
    content: @Composable () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    IconButton(
        onClick = onClick,
        enabled = enabled,
        modifier = modifier.spatialControlFocus(SpatialTokens.PillRadius),
        colors = IconButtonDefaults.iconButtonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        ),
        content = content,
    )
}

@Composable
fun SpatialLeadingIcon(
    @DrawableRes drawableRes: Int,
    contentDescription: String? = null,
    tint: Color = Color.Unspecified,
) {
    val resolvedTint = when {
        tint != Color.Unspecified -> tint
        LocalContentColor.current != Color.Unspecified -> LocalContentColor.current
        else -> LocalSpatialPalette.current.primaryInk
    }
    Icon(
        painter = painterResource(drawableRes),
        contentDescription = contentDescription,
        modifier = Modifier.size(20.dp),
        tint = resolvedTint,
    )
}

/**
 * Pure JVM typography scale metrics ensuring monotonic heading hierarchy (H1 > H2 > H3 > H4 == Body > H5 > Meta)
 * and readable line-height ratios (`>= 1.2x` font size) across Compact, Standard, and Comfortable scales.
 */
internal object SpatialTypographyMetrics {
    fun bodyFontSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(SpatialTokens.BodyFontSize.value, minSp = 15.5f)

    fun bodyLineHeightSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(25f, minSp = 22f)

    fun metaFontSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(SpatialTokens.MetaFontSize.value, minSp = SpatialTypographyScale.MIN_READABLE_SP)

    fun metaLineHeightSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(19f, minSp = 17f)

    fun subtitleFontSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(SpatialTokens.SubTitleFontSize.value, minSp = 16.5f)

    fun subtitleLineHeightSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(24f, minSp = 21.5f)

    fun titleFontSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(SpatialTokens.TitleFontSize.value, minSp = 20f)

    fun titleLineHeightSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(29f, minSp = 26f)

    fun heroTitleFontSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(SpatialTokens.HeroTitleFontSize.value, minSp = 25f)

    fun heroTitleLineHeightSp(scale: SpatialTypographyScale): Float =
        scale.scaleSp(34f, minSp = 30f)

    fun headingFontSp(level: Int, scale: SpatialTypographyScale): Float = when (level) {
        1 -> titleFontSp(scale)
        2 -> scale.scaleSp(SpatialTokens.Heading2FontSize.value, minSp = 18.2f)
        3 -> subtitleFontSp(scale)
        4 -> bodyFontSp(scale)
        else -> scale.scaleSp(SpatialTokens.Heading5FontSize.value, minSp = 13.8f)
    }

    fun headingLineHeightSp(level: Int, scale: SpatialTypographyScale): Float = when (level) {
        1 -> titleLineHeightSp(scale)
        2 -> scale.scaleSp(26.5f, minSp = 24f)
        3 -> subtitleLineHeightSp(scale)
        4 -> bodyLineHeightSp(scale)
        else -> scale.scaleSp(20.5f, minSp = 18.5f)
    }
}

@Composable
fun spatialBodyStyle(): TextStyle {
    val scale = LocalSpatialTypographyScale.current
    return PicoTheme.typography.bodyLargeMultiline.copy(
        fontSize = SpatialTypographyMetrics.bodyFontSp(scale).sp,
        fontWeight = FontWeight.Medium,
        lineHeight = SpatialTypographyMetrics.bodyLineHeightSp(scale).sp,
    )
}

@Composable
fun spatialMetaStyle(): TextStyle {
    val scale = LocalSpatialTypographyScale.current
    return PicoTheme.typography.labelMedium.copy(
        fontSize = SpatialTypographyMetrics.metaFontSp(scale).sp,
        fontWeight = FontWeight.Medium,
        lineHeight = SpatialTypographyMetrics.metaLineHeightSp(scale).sp,
    )
}

@Composable
fun spatialSubtitleStyle(): TextStyle {
    val scale = LocalSpatialTypographyScale.current
    return PicoTheme.typography.titleMedium.copy(
        fontSize = SpatialTypographyMetrics.subtitleFontSp(scale).sp,
        fontWeight = FontWeight.SemiBold,
        lineHeight = SpatialTypographyMetrics.subtitleLineHeightSp(scale).sp,
    )
}

@Composable
fun spatialTitleStyle(): TextStyle {
    val scale = LocalSpatialTypographyScale.current
    return PicoTheme.typography.titleLarge.copy(
        fontSize = SpatialTypographyMetrics.titleFontSp(scale).sp,
        fontWeight = FontWeight.SemiBold,
        lineHeight = SpatialTypographyMetrics.titleLineHeightSp(scale).sp,
    )
}

@Composable
fun spatialHeroTitleStyle(): TextStyle {
    val scale = LocalSpatialTypographyScale.current
    return PicoTheme.typography.titleLarge.copy(
        fontSize = SpatialTypographyMetrics.heroTitleFontSp(scale).sp,
        fontWeight = FontWeight.SemiBold,
        lineHeight = SpatialTypographyMetrics.heroTitleLineHeightSp(scale).sp,
    )
}

@Composable
fun spatialHeadingStyle(level: Int): TextStyle {
    val scale = LocalSpatialTypographyScale.current
    val base = when (level) {
        1 -> PicoTheme.typography.titleLarge
        2, 3 -> PicoTheme.typography.titleMedium
        4 -> PicoTheme.typography.bodyLargeMultiline
        else -> PicoTheme.typography.labelMedium
    }
    return base.copy(
        fontSize = SpatialTypographyMetrics.headingFontSp(level, scale).sp,
        fontWeight = FontWeight.SemiBold,
        lineHeight = SpatialTypographyMetrics.headingLineHeightSp(level, scale).sp,
    )
}

/**
 * Light baseline accents shared with non-composable 3D orb visuals (`VoiceOrbVisuals`) and `SpaceProGlassTest`.
 * Composable UI reads `LocalSpatialPalette.current` so Light and Dark modes stay strictly accessible.
 */
object SpatialAccents {
    val ReadingSurface = Color.White
    val ReadingInset = Color(0xFFF3F5F6)
    val FocusInk = Color(0xFF0064C8)
    val TabIndicator = Color(0xFF41454B)
    val DividerInk = Color(0x171A1C20)
    val UserBubbleSurface = Color(0xFFE3EDFD)
    val AttentionAmber = Color(0xFFA35A00)
    val AttentionAmberContainer = Color(0xFFFFF5E3)
    val WorkingGreen = Color(0xFF1D7A4C)
    val UnreadBlue = Color(0xFF0064C8)
    val DangerRed = Color(0xFFD1342C)
    val DangerContainer = Color(0xFFFFEEEE)
    val UserBlue = Color(0xFF007AFF)
    val HighlightAmber = Color(0xFFFFB224)
    val UnavailableGrey = Color(0xFF9CA3AF)
    val UnavailableAmber = Color(0xFFB8A27A)
}

internal val spatialWindowColors = defaultColorScheme(
    labelPrimary = Color(0xFF0D0D0D),
    labelSecondary = Color(0xFF454A52),
    labelTertiary = Color(0xFF636366),
    labelQuaternary = Color(0xFF767B84),
    labelPrimaryLight = Color.White,
    fillPrimary = Color(0xFF007AFF),
    fillSecondary = Color(0x14000000),
    fillTertiary = Color(0x0C000000),
    dividerLine = SpatialAccents.DividerInk,
)

@Composable
fun StatusDot(color: Color, size: Dp = 10.dp) {
    Box(modifier = Modifier.size(size).clip(CircleShape).background(color))
}

@Composable
fun SessionMark(@DrawableRes icon: Int, modifier: Modifier = Modifier) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier.size(SpatialTokens.MarkSize)
            .clip(RoundedCornerShape(SpatialTokens.GapCozy))
            .background(palette.controlFill),
        contentAlignment = Alignment.Center,
    ) {
        SpatialLeadingIcon(icon, tint = palette.secondaryInk)
    }
}

@Composable
fun SpatialSegment(label: String, selected: Boolean, onClick: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier.spatialCompactHitTarget()
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(if (selected) palette.selectedSurface else Color.Transparent)
            .spatialControlFocus(SpatialTokens.PillRadius)
            .spatialHoverEffect()
            .selectable(selected = selected, role = Role.Tab, onClick = onClick)
            .padding(horizontal = SpatialTokens.GapMin),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            label,
            style = spatialMetaStyle(),
            color = if (selected) palette.primaryInk else palette.secondaryInk,
            maxLines = 1,
        )
        if (selected) {
            Box(
                Modifier.align(Alignment.BottomCenter)
                    .padding(bottom = 6.dp)
                    .size(width = 16.dp, height = 3.dp)
                    .background(palette.accent, CircleShape),
            )
        }
    }
}

/** Canonical Persona agent state colors (`DESIGN_SYSTEM.md` §2.1 / `spec/tokens/color.status.json`). */
@Composable
fun agentStateColor(state: AgentState): Color {
    val palette = LocalSpatialPalette.current
    return when (state) {
        AgentState.NeedsYou -> palette.needsYouText
        AgentState.Working -> palette.workingText
        AgentState.Unread -> palette.unreadText
        AgentState.Idle -> palette.tertiaryInk
        AgentState.Offline, AgentState.Unknown -> PicoTheme.colorScheme.labelQuaternary
    }
}

@Composable
fun agentStateDotColor(state: AgentState): Color {
    val palette = LocalSpatialPalette.current
    return when (state) {
        AgentState.NeedsYou -> palette.needsYouDot
        AgentState.Working -> palette.workingDot
        AgentState.Unread -> palette.unreadDot
        AgentState.Idle -> palette.tertiaryInk.copy(alpha = 0.55f)
        AgentState.Offline, AgentState.Unknown -> palette.tertiaryInk.copy(alpha = 0.30f)
    }
}

@StringRes
fun agentStateLabelRes(state: AgentState): Int = when (state) {
    AgentState.NeedsYou -> R.string.spacepro_state_needs_you
    AgentState.Working -> R.string.spacepro_state_working
    AgentState.Unread -> R.string.spacepro_state_unread
    AgentState.Idle -> R.string.spacepro_state_seen
    AgentState.Offline -> R.string.spacepro_state_offline
    AgentState.Unknown -> R.string.spacepro_state_unknown
}

@Composable
fun interactionKindLabel(kind: String): String = stringResource(
    when (kind) {
        "permission" -> R.string.spacepro_request_kind_permission
        "plan" -> R.string.spacepro_request_kind_plan
        "question" -> R.string.spacepro_request_kind_question
        "screen" -> R.string.spacepro_request_kind_screen
        else -> R.string.spacepro_request_kind_other
    },
)

/** Formats large token counts compactly (e.g. 12.4K, 1.8M, 10.4B). */
fun formatCompactTokens(tokens: Long): String = when {
    tokens >= 1_000_000_000L -> String.format(java.util.Locale.US, "%.1fB", tokens / 1_000_000_000.0)
    tokens >= 1_000_000L -> String.format(java.util.Locale.US, "%.1fM", tokens / 1_000_000.0)
    tokens >= 1_000L -> String.format(java.util.Locale.US, "%.1fK", tokens / 1_000.0)
    else -> tokens.toString()
}

/** Crisp 6DoF controller tactile confirmation for explicit high-intent actions only (zero hover buzz). */
@Composable
fun rememberSpatialConfirmHaptic(): () -> Unit {
    val haptic = LocalHandControllerHaptic.current
    return remember(haptic) {
        {
            try {
                haptic.feedback(HandControllerHapticType.Press, HandController.Right)
                haptic.feedback(HandControllerHapticType.Press, HandController.Left)
            } catch (_: Throwable) {
                // Non-spatial preview hosts without controller haptics degrade silently.
            }
        }
    }
}

enum class SpatialSoundCue { Click, On, Off, Success, Close }

/** Commit-only PICO OS 6 spatial audio feedback via `LocalAudioEffectPlayer` (zero hover noise). */
@Composable
fun rememberSpatialAudioFeedback(): (SpatialSoundCue) -> Unit {
    val player = LocalAudioEffectPlayer.current
    return remember(player) {
        { cue ->
            val effect = when (cue) {
                SpatialSoundCue.Click -> SpatialSoundEffect.OpClick
                SpatialSoundCue.On -> SpatialSoundEffect.StateOn
                SpatialSoundCue.Off -> SpatialSoundEffect.StateOff
                SpatialSoundCue.Success -> SpatialSoundEffect.StateSuccess
                SpatialSoundCue.Close -> SpatialSoundEffect.OpClose
            }
            try {
                player.playSystem(effect)
            } catch (_: Throwable) {
                // Non-PICO preview hosts gracefully no-op.
            }
        }
    }
}

@Composable
fun localizedNotice(raw: String): String {
    val trimmed = raw.trim()
    val resId = coreOrHubErrorRes(trimmed.lowercase())
    return if (resId != null) stringResource(resId) else trimmed
}

@StringRes
internal fun coreOrHubErrorRes(lower: String): Int? = when (lower) {
    "core_err_start_rejected" -> R.string.spacepro_err_core_start_rejected
    "core_err_api_no_gpu" -> R.string.spacepro_err_core_api_no_gpu
    "core_err_api_overloaded" -> R.string.spacepro_err_core_api_overloaded
    "core_err_api_login" -> R.string.spacepro_err_core_api_login
    "core_err_api_rate_limited" -> R.string.spacepro_err_core_api_rate_limited
    "core_err_api_timeout" -> R.string.spacepro_err_core_api_timeout
    "core_err_api_connection" -> R.string.spacepro_err_core_api_connection
    "core_err_api_bad_request" -> R.string.spacepro_err_core_api_bad_request
    "core_err_api_unavailable" -> R.string.spacepro_err_core_api_unavailable
    "core_err_api_failed" -> R.string.spacepro_err_core_api_failed
    "core_err_request_expired" -> R.string.spacepro_err_core_request_expired
    "terminal_input_disconnected" -> R.string.spacepro_terminal_input_disconnected
    "hub_err_connection_refused" -> R.string.spacepro_err_hub_connection_refused
    "hub_err_address_not_found" -> R.string.spacepro_err_hub_address_not_found
    "hub_err_unreachable" -> R.string.spacepro_err_hub_unreachable
    "hub_err_timeout" -> R.string.spacepro_err_hub_timeout
    "hub_err_certificate_mismatch" -> R.string.spacepro_err_hub_certificate_mismatch
    "hub_err_pairing_expired" -> R.string.spacepro_err_hub_pairing_expired
    "settings_err_uncertain" -> R.string.spacepro_server_settings_err_uncertain
    "server_update_candidate_changed" -> R.string.spacepro_server_updates_candidate_changed
    "server_update_source_changed" -> R.string.spacepro_server_updates_source_changed
    "server_update_sync_stale" -> R.string.spacepro_server_updates_err_sync_stale
    "hub_err_hub_mismatch" -> R.string.spacepro_err_hub_hub_mismatch
    "hub_err_tls_required" -> R.string.spacepro_err_hub_tls_required
    "hub_err_app_too_old" -> R.string.spacepro_connection_app_too_old_guidance
    "hub_err_hub_too_old" -> R.string.spacepro_connection_hub_too_old_guidance
    "hub_err_incompatible" -> R.string.spacepro_err_hub_incompatible
    "hub_err_local_network_permission" -> R.string.spacepro_err_hub_local_network_permission
    "hub_err_no_network" -> R.string.spacepro_err_hub_no_network
    "hub_err_rate_limited" -> R.string.spacepro_err_hub_rate_limited
    "hub_err_access_rejected" -> R.string.spacepro_err_hub_access_rejected
    "hub_err_server" -> R.string.spacepro_err_hub_server
    "hub_err_protocol" -> R.string.spacepro_err_hub_protocol
    "hub_err_transport" -> R.string.spacepro_err_hub_transport
    "hub_err_sender_invalid" -> R.string.spacepro_err_sender_invalid
    "hub_err_edited_text_invalid" -> R.string.spacepro_err_edited_text_invalid
    "hub_err_voice_lint_ack_required" -> R.string.spacepro_err_voice_lint_ack_required
    "hub_err_approved_text_mismatch" -> R.string.spacepro_err_approved_text_mismatch
    "hub_err_invalid_edit_reason" -> R.string.spacepro_err_invalid_edit_reason
    "hub_err_unknown" -> R.string.spacepro_err_hub_unknown
    "hub_err_computer_offline" -> R.string.spacepro_err_hub_computer_offline
    "hub_err_computer_reconnecting" -> R.string.spacepro_err_hub_computer_reconnecting
    "saved_prompt_err_name" -> R.string.spacepro_saved_prompts_err_name
    "saved_prompt_err_name_taken" -> R.string.spacepro_saved_prompts_err_name_taken
    "saved_prompt_err_text" -> R.string.spacepro_saved_prompts_err_text
    "saved_prompt_err_too_many" -> R.string.spacepro_saved_prompts_err_too_many
    "starred_original_unavailable" -> R.string.spacepro_starred_original_unavailable
    "agent_op_uncertain" -> R.string.spacepro_agent_op_uncertain
    else -> null
}

@Composable
fun localizedPairingError(rawCode: String): String {
    val lower = rawCode.trim().lowercase()
    coreOrHubErrorRes(lower)?.let { return stringResource(it) }
    return when {
        lower == "invalid_input" -> stringResource(R.string.spacepro_settings_pair_invalid)
        lower == SpatialAppController.SSH_TUNNEL_FAILED -> stringResource(R.string.spacepro_pair_error_ssh_tunnel)
        lower == "invalid_https_address" -> stringResource(R.string.spacepro_pair_error_https_required)
        lower == "invalid_hub_endpoint" -> stringResource(R.string.spacepro_pair_error_invalid_endpoint)
        lower == "secure_storage_unavailable" -> stringResource(R.string.spacepro_pair_error_storage_unavailable)
        lower == "password_login_in_progress" -> stringResource(R.string.spacepro_pair_error_password_in_progress)
        lower == "password_login_unavailable" -> stringResource(R.string.spacepro_pair_error_password_unavailable)
        lower == "password_login_disabled" -> stringResource(R.string.spacepro_pair_error_password_disabled)
        lower == "password_login_invalid_code" -> stringResource(R.string.spacepro_pair_error_password_invalid_code)
        lower == "password_login_expired" -> stringResource(R.string.spacepro_pair_error_password_expired)
        lower == "password_login_certificate" -> stringResource(R.string.spacepro_pair_error_password_cert)
        lower == "password_login_protocol" -> stringResource(R.string.spacepro_pair_error_password_protocol)
        lower.startsWith("password_login_") -> stringResource(R.string.spacepro_pair_error_password_failed)
        lower.contains("timeout") || lower.contains("timed out") ->
            stringResource(R.string.spacepro_pair_error_timeout)
        lower.contains("ssl") || lower.contains("tls") || lower.contains("certificate") || lower.contains("pin") ->
            stringResource(R.string.spacepro_pair_error_tls)
        lower.contains("401") || lower.contains("403") || lower.contains("unauthorized") || lower.contains("invalid token") ->
            stringResource(R.string.spacepro_pair_error_unauthorized)
        lower.contains("connect") || lower.contains("unknownhost") || lower.contains("refused") || lower.contains("unreachable") || lower.contains("route to host") || lower.contains("socket") ->
            stringResource(R.string.spacepro_pair_error_unreachable)
        else -> stringResource(R.string.spacepro_settings_pair_failed, rawCode)
    }
}

@Composable
fun localizedVoiceError(rawCode: String?): String = when (rawCode) {
    "record_audio_permission_required" -> stringResource(R.string.spacepro_voice_error_permission_required)
    "record_audio_permission_denied" -> stringResource(R.string.spacepro_voice_error_permission_denied)
    "audio_record_init_failed" -> stringResource(R.string.spacepro_voice_error_mic_init)
    "audio_record_failed" -> stringResource(R.string.spacepro_voice_error_mic_read)
    null, "" -> stringResource(R.string.spacepro_voice_error_generic)
    else -> if (rawCode.all { it.isLowerCase() || it.isDigit() || it == '_' }) {
        stringResource(R.string.spacepro_voice_error_generic)
    } else {
        rawCode
    }
}
