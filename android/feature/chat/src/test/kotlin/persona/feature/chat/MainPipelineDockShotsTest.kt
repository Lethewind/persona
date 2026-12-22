package persona.feature.chat

import android.app.Application
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Todo
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelRole
import persona.core.contracts.generated.CollaborationRoleSlug
import persona.core.contracts.generated.RolePipelineSeatState
import persona.core.contracts.generated.RolePipelineStageID
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummarySeat
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AssistantTrayEntry
import persona.core.designsystem.AssistantTrayTone
import persona.core.designsystem.JCard
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(application = Application::class, sdk = [35], qualifiers = "zh-rCN-w400dp-h800dp-xhdpi")
class MainPipelineDockShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun outDir(): File? =
        (System.getProperty("persona.shots") ?: System.getenv("PERSONA_DEMO_SHOTS_DIR"))
            ?.takeIf(String::isNotBlank)
            ?.let { File(it).apply { mkdirs() } }

    private fun sampleVerify() = RolePipelineSummary(
        state = RolePipelineState.Running,
        current = 2,
        total = 3,
        reworkRounds = 0,
        maxReworkRounds = 3,
        stages = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = true),
            RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), done = true),
            RolePipelineSummaryStage(
                RolePipelineStageID("s3"),
                RolePipelineStageKind.Verify,
                CollaborationRoleSlug("verifier"),
                current = true,
                verifySeats = listOf(
                    RolePipelineSummarySeat(CollaborationRoleSlug("sec"), RolePipelineSeatState.Passed),
                    RolePipelineSummarySeat(CollaborationRoleSlug("perf"), RolePipelineSeatState.Running),
                ),
            ),
        ),
        updatedAt = "2026-12-21T10:05:00Z",
    )

    private fun sampleRework() = RolePipelineSummary(
        state = RolePipelineState.Rework,
        current = 1,
        total = 3,
        reworkRounds = 1,
        maxReworkRounds = 3,
        stages = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = true),
            RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), current = true, sentBack = true),
            RolePipelineSummaryStage(RolePipelineStageID("s3"), RolePipelineStageKind.Review, CollaborationRoleSlug("reviewer")),
        ),
        lastFinding = "重试退避在断网恢复时缺少随机抖动。",
        updatedAt = "2026-12-21T10:04:00Z",
    )

    private fun capture(tag: String, file: File) {
        val bitmap = rule.onNodeWithTag(tag).captureToImage().asAndroidBitmap()
        file.outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    @Test fun renderDemoScreenshotsWhenRequested() {
        val dir = outDir() ?: return
        val singleTodo = Todo(id = "p1", title = "修复弱网登录闪退", origin = "main", rolePipeline = sampleVerify())
        val reworkTodo = Todo(id = "p2", title = "优化同步队列背压", origin = "main", rolePipeline = sampleRework())
        val singleItem = RolePipelineDockItem(singleTodo, singleTodo.rolePipeline!!)
        val reworkItem = RolePipelineDockItem(reworkTodo, reworkTodo.rolePipeline!!)
        val roles = CollaborationRoles(
            mapOf(
                "coder" to ModelRole(tier = ModelProfileTier(displayName = "代码实现")),
                "verifier" to ModelRole(tier = ModelProfileTier(displayName = "验证")),
                "architect" to ModelRole(tier = ModelProfileTier(displayName = "架构")),
            ),
        )

        var mode by mutableIntStateOf(0)
        rule.setContent {
            val dark = mode == 1 || mode == 3
            PersonaTheme(darkTheme = dark, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalCollaborationRoles provides roles) {
                    val palette = PersonaTheme.palette
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(390.dp)
                            .background(palette.background)
                            .padding(Tokens.Space.l),
                    ) {
                        when (mode) {
                            0 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                                JCard(Modifier.fillMaxWidth(), padding = Tokens.Space.m) {
                                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                                        Text("修复弱网登录闪退", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                        PipelineLaunchReceipt(singleItem.summary)
                                    }
                                }
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(singleItem), expanded = false, onToggle = {})
                                    AssistantTrayEntry("进行中", 2, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            1 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                MainPipelineDockCard(listOf(singleItem), selectedId = singleItem.todo.id, onSelect = {}, onOpenTask = {}, onSwapRole = { _, _ -> }, onCollapse = {})
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(singleItem), expanded = true, onToggle = {})
                                    AssistantTrayEntry("进行中", 2, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            2 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                MainPipelineDockCard(listOf(reworkItem, singleItem), selectedId = null, onSelect = {}, onOpenTask = {}, onSwapRole = { _, _ -> }, onCollapse = {})
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(reworkItem, singleItem), expanded = true, onToggle = {})
                                    AssistantTrayEntry("进行中", 3, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            else -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                JCard(Modifier.fillMaxWidth(), padding = Tokens.Space.m) {
                                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                        Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                            Text("进行中 · 3 项", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            Text("2 条流水线", style = PersonaTheme.type.micro, color = palette.accent)
                                        }
                                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                            Text("更新接口错误码文档", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            Text("普通任务 · 进行中", style = PersonaTheme.type.caption, color = palette.ink2)
                                        }
                                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                            Text("修复弱网登录闪退", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            RolePipelineMiniRail(singleItem.summary)
                                        }
                                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                            Text("优化同步队列背压", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            RolePipelineMiniRail(reworkItem.summary)
                                        }
                                    }
                                }
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(reworkItem, singleItem), expanded = false, onToggle = {})
                                    AssistantTrayEntry("进行中", 3, AssistantTrayTone.Progress, true, "展开", {})
                                }
                            }
                        }
                    }
                }
            }
        }

        val names = listOf(
            "android-single-collapsed-light.png",
            "android-single-expanded-dark.png",
            "android-multi-rework-light.png",
            "android-mixed-progress-tray-dark.png",
        )
        for ((index, name) in names.withIndex()) {
            rule.runOnIdle { mode = index }
            rule.waitForIdle()
            capture("shot", File(dir, name))
        }
    }
}
