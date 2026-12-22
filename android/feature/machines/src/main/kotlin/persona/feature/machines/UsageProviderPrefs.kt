package persona.feature.machines

import android.content.Context
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext

/*
 * The account types this phone leaves out of "Subscription limits" (#13173). The hub's own list (`usage.hidden_providers`, #11767) is
 * written from the admin page only, which a phone's device credentials cannot reach (docs/operations/admin.md), so this is a display
 * filter kept on the phone: it can hide more than the hub does, never show what the hub hides.
 */

private const val PREFS = "usage_view"
private const val HIDDEN = "hidden_providers"
private const val PERCENT_SCALE = "percent_scale"

internal fun readHiddenUsageProviders(context: Context): Set<String> =
    context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getStringSet(HIDDEN, emptySet()).orEmpty().toSet()

internal fun writeHiddenUsageProviders(context: Context, hidden: Set<String>) {
    context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit().putStringSet(HIDDEN, hidden).apply()
}

/** The quota value scale (#36013); absent or an unknown value reads as the historical [UsagePercentScale.Used]. */
internal fun readUsagePercentScale(context: Context): UsagePercentScale =
    UsagePercentScale.fromKey(context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getString(PERCENT_SCALE, null))

internal fun writeUsagePercentScale(context: Context, scale: UsagePercentScale) {
    context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit().putString(PERCENT_SCALE, scale.key).apply()
}

/** The hidden account types and the way to show or hide one; the choice survives the app. */
@Composable
internal fun rememberHiddenUsageProviders(): Pair<Set<String>, (String, Boolean) -> Unit> {
    val context = LocalContext.current.applicationContext
    var hidden by remember { mutableStateOf(readHiddenUsageProviders(context)) }
    return hidden to { provider, show ->
        hidden = if (show) hidden - provider else hidden + provider
        writeHiddenUsageProviders(context, hidden)
    }
}

/** The quota percent scale and the way to switch it; the choice survives the app (#36013). */
@Composable
internal fun rememberUsagePercentScale(): Pair<UsagePercentScale, (UsagePercentScale) -> Unit> {
    val context = LocalContext.current.applicationContext
    var scale by remember { mutableStateOf(readUsagePercentScale(context)) }
    return scale to { next ->
        scale = next
        writeUsagePercentScale(context, next)
    }
}
