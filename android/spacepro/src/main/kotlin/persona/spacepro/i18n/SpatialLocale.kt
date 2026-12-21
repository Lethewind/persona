package persona.spacepro.i18n

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.res.AssetManager
import android.content.res.Configuration
import android.content.res.Resources
import java.util.Locale

/**
 * Resolves the UI language according to docs/protocol/i18n.md:
 * only the first preferred system language is matched (`zh*` -> `zh-Hans`, `ja*` -> `ja`, anything else -> `en`).
 */
object SpatialLocale {
    const val SYSTEM = ""
    const val ZH_HANS = "zh-Hans"
    const val EN = "en"
    const val JA = "ja"

    private const val PREFS_NAME = "persona_spacepro_prefs"
    private const val KEY_LANGUAGE = "ui_language"
    private const val KEY_APPEARANCE = "spatial_appearance"
    private const val KEY_TYPOGRAPHY_SCALE = "spatial_typography_scale"
    private const val KEY_SIDEBAR_COLLAPSED = "sidebar_collapsed"

    fun resolveSystemTag(firstPreferredTag: String?): String {
        if (firstPreferredTag.isNullOrBlank()) return EN
        val subtag = firstPreferredTag.trim().replace('_', '-').substringBefore('-').lowercase(Locale.ROOT)
        return when (subtag) {
            "zh" -> ZH_HANS
            "ja" -> JA
            else -> EN
        }
    }

    fun resolveEffectiveTag(explicitTag: String?, firstSystemTag: String?): String {
        val chosen = explicitTag?.trim().orEmpty()
        return when (chosen) {
            ZH_HANS, EN, JA -> chosen
            else -> resolveSystemTag(firstSystemTag)
        }
    }

    fun toLocale(tag: String): Locale = when (tag) {
        ZH_HANS -> Locale.forLanguageTag("zh-Hans")
        JA -> Locale.JAPANESE
        else -> Locale.ENGLISH
    }

    /** Maps SpacePro language selection to BCP-47 speech tag (`zh-CN`, `ja-JP`, `en-US`). */
    fun toBcp47SpeechTag(languageTag: String, systemTag: String = Locale.getDefault().toLanguageTag()): String =
        when (resolveEffectiveTag(languageTag, systemTag)) {
            ZH_HANS -> "zh-CN"
            JA -> "ja-JP"
            else -> "en-US"
        }

    fun loadSavedSelection(context: Context): String =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_LANGUAGE, SYSTEM)
            .orEmpty()

    fun saveSelection(context: Context, tag: String) {
        val normalized = if (tag in setOf(ZH_HANS, EN, JA)) tag else SYSTEM
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_LANGUAGE, normalized)
            .apply()
    }

    fun loadAppearanceKey(context: Context): String =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_APPEARANCE, "system")
            .orEmpty()

    fun saveAppearanceKey(context: Context, key: String) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_APPEARANCE, key)
            .apply()
    }

    fun loadTypographyScaleKey(context: Context): String =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_TYPOGRAPHY_SCALE, "standard")
            .orEmpty()

    fun saveTypographyScaleKey(context: Context, key: String) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_TYPOGRAPHY_SCALE, key)
            .apply()
    }

    fun loadSidebarCollapsed(context: Context): Boolean =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_SIDEBAR_COLLAPSED, false)

    fun saveSidebarCollapsed(context: Context, collapsed: Boolean) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putBoolean(KEY_SIDEBAR_COLLAPSED, collapsed)
            .apply()
    }

    /** Walks a [ContextWrapper] chain to locate the hosting [Activity], matching PICO SpatialView's lookup. */
    fun findActivity(context: Context?): Activity? {
        var current = context
        val seen = HashSet<Context>(8)
        while (current != null && seen.add(current)) {
            if (current is Activity) return current
            current = (current as? ContextWrapper)?.baseContext
        }
        return null
    }

    /**
     * Used inside [Activity.attachBaseContext]: returns a configuration-scoped base context before the
     * [Activity] instance itself is attached.
     */
    fun wrapBaseContext(newBase: Context, explicitTag: String = loadSavedSelection(newBase)): Context =
        createLocalizedConfigContext(newBase, explicitTag)

    /**
     * Wraps [base] with localized [Resources] while preserving the [ContextWrapper] ancestor chain to the
     * host [Activity]. Returning a detached `ContextImpl` from [Context.createConfigurationContext] breaks
     * PICO OS 6 `SpatialView` (`ContextExtKt.findActivity`) and other Activity-bound spatial containers.
     */
    fun wrapContext(
        base: Context,
        explicitTag: String = loadSavedSelection(base),
        baseConfiguration: Configuration = base.resources.configuration,
    ): Context {
        val configContext = createLocalizedConfigContext(base, explicitTag, baseConfiguration)
        return LocalizedActivityContext(base = base, configContext = configContext)
    }

    private fun createLocalizedConfigContext(
        base: Context,
        explicitTag: String,
        baseConfiguration: Configuration = base.resources.configuration,
    ): Context {
        val systemFirst = baseConfiguration.locales.let { list ->
            if (list.isEmpty) Locale.getDefault().toLanguageTag() else list[0].toLanguageTag()
        }
        val effective = resolveEffectiveTag(explicitTag, systemFirst)
        val locale = toLocale(effective)
        val config = Configuration(baseConfiguration)
        config.setLocale(locale)
        return base.createConfigurationContext(config)
    }

    private class LocalizedActivityContext(
        base: Context,
        private val configContext: Context,
    ) : ContextWrapper(base) {
        override fun getResources(): Resources = configContext.resources
        override fun getAssets(): AssetManager = configContext.assets
    }
}
