package persona.feature.agents

import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import java.util.UUID
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.core.contracts.TODO_IMAGE_MAX_COUNT
import persona.core.contracts.TodoImage
import persona.core.designsystem.decodePicture

private const val TODO_IMAGE_THUMB_MAX_SIDE = 320

internal enum class StoredImageLoadState {
    Queued,
    Loading,
    Ready,
    Failed,
}

internal data class StoredImageEntry(
    val image: TodoImage,
    val path: String,
    val state: StoredImageLoadState = StoredImageLoadState.Queued,
    val bytes: ByteArray? = null,
    val thumbnail: ImageBitmap? = null,
)

/** One validated image staged for a new to-do before `POST /api/v1/todos`. */
internal data class StagedTodoImage(
    val id: String,
    val name: String,
    val mime: String,
    val width: Int,
    val height: Int,
    val bytes: ByteArray,
    val thumbnail: ImageBitmap? = null,
)

/**
 * State holder for picking, preparing, previewing, confirming removal, and submitting images in [NewTodoSheet].
 * Keeps a stable `X-Persona-Op-Id` across retries until draft text or staged image IDs change.
 */
@Stable
internal class NewTodoImagesState(
    private val idFactory: () -> String = { UUID.randomUUID().toString() },
) {
    var staged by mutableStateOf<List<StagedTodoImage>>(emptyList())
        private set
    var preparingCount by mutableIntStateOf(0)
        private set
    var errorMessage by mutableStateOf<String?>(null)
    var statusMessage by mutableStateOf<String?>(null)
    var pendingRemoveId by mutableStateOf<String?>(null)
    var previewImageId by mutableStateOf<String?>(null)

    private var operationKey: String = ""
    private var operationId: String = idFactory()

    val canAddMore: Boolean get() = staged.size + preparingCount < TODO_IMAGE_MAX_COUNT
    val remainingSlots: Int get() = (TODO_IMAGE_MAX_COUNT - staged.size - preparingCount).coerceAtLeast(0)

    fun beginPreparing(count: Int) {
        if (count > 0) preparingCount += count
    }

    fun finishPreparingOne() {
        if (preparingCount > 0) preparingCount--
    }

    fun addStaged(
        ready: TodoImagePrepResult.Ready,
        thumbnail: ImageBitmap? = null,
    ): StagedTodoImage? {
        if (staged.size >= TODO_IMAGE_MAX_COUNT) return null
        val item = StagedTodoImage(
            id = idFactory(),
            name = ready.fileName,
            mime = ready.mime,
            width = ready.width,
            height = ready.height,
            bytes = ready.bytes,
            thumbnail = thumbnail,
        )
        staged = staged + item
        statusMessage = null
        return item
    }

    fun appendError(message: String) {
        if (message.isBlank()) return
        errorMessage = errorMessage?.takeIf(String::isNotBlank)?.let { "$it\n$message" } ?: message
    }

    fun requestRemove(id: String) {
        if (staged.any { it.id == id }) {
            pendingRemoveId = id
        }
    }

    fun cancelRemove() {
        pendingRemoveId = null
    }

    /** Confirms removal of [id] and returns the removed image so UI can display clear confirmation feedback. */
    fun confirmRemove(id: String): StagedTodoImage? {
        val removed = staged.firstOrNull { it.id == id } ?: return null
        staged = staged.filterNot { it.id == id }
        if (pendingRemoveId == id) pendingRemoveId = null
        if (previewImageId == id) previewImageId = null
        errorMessage = null
        return removed
    }

    /** Returns a stable UUID for `X-Persona-Op-Id`, refreshing only if draft text or staged image IDs changed. */
    fun resolveOperationId(title: String, notes: String): String {
        val key = "${title.trim()}|${notes.trim()}|${staged.joinToString(",") { it.id }}"
        if (key != operationKey) {
            operationKey = key
            operationId = idFactory()
        }
        return operationId
    }

    fun reset() {
        staged = emptyList()
        preparingCount = 0
        errorMessage = null
        statusMessage = null
        pendingRemoveId = null
        previewImageId = null
        operationKey = ""
        operationId = idFactory()
    }
}

internal suspend fun defaultDecodeTodoThumb(bytes: ByteArray): ImageBitmap? = withContext(Dispatchers.IO) {
    runCatching { decodePicture(bytes, TODO_IMAGE_THUMB_MAX_SIDE, atMost = true).asImageBitmap() }.getOrNull()
}
