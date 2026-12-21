package persona.spacepro.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.state.SpatialTypographyScale

/**
 * Secondary Settings display-comfort section inside Settings → Language & Appearance:
 * lets headset users tune spatial reading density (`Compact` / `Standard` / `Comfortable`) across
 * all 5 spatial windows with an immediate inline reading preview.
 */
@Composable
internal fun SpatialTypographyScaleSection(
    selectedScale: SpatialTypographyScale,
    onSelectScale: (SpatialTypographyScale) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = stringResource(R.string.spacepro_typography_scale_title),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Text(
                text = stringResource(R.string.spacepro_typography_scale_subtitle),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
        Row(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            SpatialTypographyScale.entries.forEach { scale ->
                val isSelected = selectedScale == scale
                val labelRes = when (scale) {
                    SpatialTypographyScale.Compact -> R.string.spacepro_typography_scale_compact
                    SpatialTypographyScale.Standard -> R.string.spacepro_typography_scale_standard
                    SpatialTypographyScale.Comfortable -> R.string.spacepro_typography_scale_comfortable
                }
                Button(
                    onClick = { onSelectScale(scale) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier
                        .spatialHitTarget()
                        .semantics {
                            selected = isSelected
                            role = Role.RadioButton
                        },
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (isSelected) palette.accent else palette.controlFill,
                        contentColor = if (isSelected) PicoTheme.colorScheme.labelPrimaryLight else palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(labelRes),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .readingSurface(fill = palette.readingInset, radius = SpatialTokens.ControlRadius)
                .padding(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_typography_scale_preview_title),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Text(
                text = stringResource(R.string.spacepro_typography_scale_preview_meta),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
    }
}
