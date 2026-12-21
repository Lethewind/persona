package persona.feature.chat

import androidx.compose.ui.platform.LocalResources
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.text.selection.DisableSelection
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextLinkStyles
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import coil3.ImageLoader
import coil3.compose.AsyncImage
import coil3.decode.DataSource
import coil3.decode.ImageSource
import coil3.fetch.Fetcher
import coil3.fetch.SourceFetchResult
import coil3.key.Keyer
import coil3.request.Options
import com.mikepenz.markdown.compose.MarkdownElement
import com.mikepenz.markdown.compose.components.markdownComponents
import com.mikepenz.markdown.compose.elements.MarkdownBlockQuote
import com.mikepenz.markdown.compose.elements.MarkdownBulletList
import com.mikepenz.markdown.compose.elements.MarkdownOrderedList
import com.mikepenz.markdown.compose.elements.listDepth
import com.mikepenz.markdown.m3.markdownColor
import com.mikepenz.markdown.m3.markdownTypography
import com.mikepenz.markdown.m3.Markdown
import com.mikepenz.markdown.model.MarkdownPadding
import com.mikepenz.markdown.model.markdownAnimations
import com.mikepenz.markdown.model.markdownDimens
import com.mikepenz.markdown.model.markdownPadding
import org.intellij.markdown.MarkdownTokenTypes
import com.mikepenz.markdown.model.State as MarkdownResult
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.designsystem.*
import persona.core.designsystem.WorkStep as TimelineStep
import persona.core.designsystem.dense
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import persona.core.designsystem.row
import persona.core.domain.lines.*
import persona.core.domain.views.AssistantFence
import androidx.compose.runtime.key
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.withContext
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import okio.FileSystem
import okio.Path.Companion.toOkioPath

internal val LocalChatMarkdownCache = staticCompositionLocalOf<ChatMarkdownCache?> { null }
internal val LocalChatAwaitingApprovalSteps = compositionLocalOf<Set<String>> { emptySet() }

/**
 * Markdown in a conversation. A message's words pass [selectable] false: a long press on a message opens its menu (whose
 * "Select" shows the text to select from), and a SelectionContainer would take the press (docs/android/android.md, the old App's
 * lessons). Text without that menu (thinking, a plan, a recap) stays selectable. [streaming]: a reply's row says whether
 * it is still streaming ([ChatMarkdownCache.parseRenderState]).
 */
@Composable
internal fun ChatMarkdown(text: String, id: String = text,
    bodyStyle: TextStyle = PersonaTheme.type.body, color: Color = PersonaTheme.palette.ink, selectable: Boolean = true,
    viewKeys: ((Int) -> String)? = null, streaming: Boolean? = null) {
    if (selectable) SelectionContainer {
        CompositionLocalProvider(LocalChatLinkMenu provides null) {
            ChatMarkdownBody(text, id, bodyStyle, color, viewKeys, streaming)
        }
    }
    else ChatMarkdownBody(text, id, bodyStyle, color, viewKeys, streaming)
}

/**
 * Public streaming Markdown renderer shared with overlays (e.g. Digital Assistant quick sheet). [viewKeys] maps a
 * ```persona-view block's number in [text] to its card key (`<item id>/<n>`), as the chat passes it, so a card the hub
 * registered answers; the blocks draw as cards only where [persona.core.designsystem.LocalViewBlocks] is provided.
 */
@Composable
fun StreamingReplyMarkdown(
    text: String,
    id: String = text,
    streaming: Boolean = false,
    bodyStyle: TextStyle = PersonaTheme.type.body,
    color: Color = PersonaTheme.palette.ink,
    selectable: Boolean = false,
    viewKeys: ((Int) -> String)? = null,
) = ChatMarkdown(
    text = text,
    id = id,
    bodyStyle = bodyStyle,
    color = color,
    selectable = selectable,
    viewKeys = viewKeys,
    streaming = streaming,
)

@Composable
private fun DrawAssistantFence(fence: AssistantFence, id: String, viewKeys: ((Int) -> String)?) {
    val blocks = LocalViewBlocks.current
    when {
        blocks == null -> CodeText(fence.raw.trimEnd('\n', '\r'), fence.language, syntax = true, disclosureKey = "card")
        // Share shows the visible card without actions or its JSON.
        LocalInPicture.current -> InterfaceContent { blocks.picture(fence.language, fence.raw, fence.complete, fence.index) }
        fence.isView -> DisableSelection {
            InterfaceContent { blocks.block(viewKeys?.invoke(fence.index) ?: "$id/local/${fence.index}", fence.raw, fence.complete) }
        }
        else -> {
            val card = remember(blocks, fence.raw, fence.complete) { if (fence.complete) blocks.parse(fence.language, fence.raw) else null }
            if (card != null) DisableSelection { InterfaceContent { blocks.draw(card) } }
            else CodeText(fence.raw.trimEnd('\n', '\r'), fence.language, syntax = true, disclosureKey = "card")
        }
    }
}

@Composable
private fun ChatMarkdownBody(
    text: String,
    id: String,
    bodyStyle: TextStyle,
    color: Color,
    viewKeys: ((Int) -> String)? = null,
    streaming: Boolean? = null,
) {
    val gallery = LocalReplyGallery.current
    val render = rememberPreparedChatMarkdown(text, id, streaming, gallery)
    if (render == null || render.failed) {
        // Never show the renderer's internal picture markers while a parse is pending.
        val plain = when {
            gallery == null -> text
            text == gallery.document.markdown -> gallery.document.original
            else -> null
        }
        if (plain != null) DrawChatMarkdownFallback(plain, id, bodyStyle.copy(color = color), viewKeys)
        return
    }
    // Readers, selections and shared pictures need the entire message in one layout.
    Column(Modifier.fillMaxWidth()) {
        render.blocks.forEachIndexed { index, block ->
            key(block.offset) {
                if (index > 0 && (block.fence != null || render.blocks[index - 1].fence != null)) {
                    Spacer(Modifier.height(Tokens.Space.s))
                }
                DrawChatMarkdownBlock(block, id, bodyStyle, color, viewKeys)
            }
        }
    }
}

/** Keep cards present while a longer parse is pending, including in the share picture. */
@Composable
private fun DrawChatMarkdownFallback(
    text: String,
    id: String,
    style: TextStyle,
    viewKeys: ((Int) -> String)?,
) {
    val cards = remember(text) { PathLinks.cardFences(text) }
    if (cards.isEmpty()) {
        ChatLinkText(text, Modifier.fillMaxWidth(), style)
        return
    }
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        var from = 0
        for (card in cards) {
            text.substring(from, card.start).takeUnless(String::isBlank)?.let {
                ChatLinkText(it, Modifier.fillMaxWidth(), style)
            }
            key(card.start) { DrawAssistantFence(card, id, viewKeys) }
            from = card.end
        }
        text.substring(from).takeUnless(String::isBlank)?.let { ChatLinkText(it, Modifier.fillMaxWidth(), style) }
    }
}

@Composable
internal fun rememberPreparedChatMarkdown(
    text: String,
    id: String,
    streaming: Boolean?,
    gallery: ReplyGallery? = LocalReplyGallery.current,
    requireCurrentMode: Boolean = false,
): ChatMarkdownRenderState? {
    val cache = LocalChatMarkdownCache.current ?: remember { ChatMarkdownCache() }
    val actions = LocalChatRowActions.current
    val presence = actions?.paths
    val open = actions?.openPath
    val galleryLinks = gallery?.linkableLocalPaths().orEmpty()
    val pathsStream = remember(id, streaming == true) { AssistantAncillaryStream { _, _ -> } }
    val linksStream = remember(id, streaming == true) { AssistantAncillaryStream { _, _ -> } }
    val asked = when {
        presence == null -> emptyList()
        streaming == true -> pathsStream.update(text, linkable = emptySet()).paths
        else -> remember(text) { PathLinks.asked(text) }
    }
    if (presence != null && asked.isNotEmpty()) LaunchedEffect(presence, asked) { presence.ask(asked) }
    val linkable = buildSet {
        if (presence != null && open != null) asked.filterTo(this, presence::linkable)
        if (presence == null) addAll(galleryLinks) else galleryLinks.filterTo(this, presence::linkable)
    }
    val source = when {
        linkable.isEmpty() -> text
        streaming == true -> linksStream.update(text, linkable = linkable).linkedMarkdown
        else -> remember(text, linkable) { PathLinks.markdown(text, linkable) }
    }
    return rememberChatMarkdownRenderState(cache, id, source, streaming, requireCurrentMode)
}

/** The same block renderer serves the viewport and the full-message reader and share card. */
@Composable
internal fun DrawChatMarkdownBlock(
    block: ChatMarkdownBlock,
    id: String,
    bodyStyle: TextStyle = PersonaTheme.type.body,
    color: Color = PersonaTheme.palette.ink,
    viewKeys: ((Int) -> String)? = null,
) {
    val content = block.content
    if (content is ChatMarkdownBlockContent.Card) {
        DrawAssistantFence(content.fence, id, viewKeys)
        return
    }
    val gallery = LocalReplyGallery.current
    val open = LocalChatRowActions.current?.openPath
    val outer = LocalUriHandler.current
    val uriHandler = remember(outer, open, gallery) {
        if (open == null && gallery == null) outer else PathLinks.handler(outer, open, gallery?.let { it::openLocalPath })
    }
    val padding = markdownPadding(blockQuote = PaddingValues(start = Tokens.Space.m), blockQuoteBar = PaddingValues.Absolute())
    CompositionLocalProvider(LocalUriHandler provides uriHandler) {
        Column(Modifier.fillMaxWidth()) {
            // Account for invisible AST siblings without emitting a lazy row or composable for every newline.
            val spacerPx = with(LocalDensity.current) { padding.block.roundToPx() }
            val before = with(LocalDensity.current) { (spacerPx * (block.leadingSpacers + 1)).toDp() }
            Spacer(Modifier.height(before))
            when (content) {
                is ChatMarkdownBlockContent.Formatted -> DrawFormattedChatMarkdown(content, bodyStyle, color, gallery, padding)
                is ChatMarkdownBlockContent.Indented -> CodeText(content.code, bar = true, disclosureKey = "code")
                is ChatMarkdownBlockContent.Fenced -> {
                    val document = gallery?.document
                    val group = remember(document, content.pictureMarker) {
                        content.pictureMarker?.let { document?.picturesIn(it) }
                    }
                    if (gallery != null && group != null) ReplyPictureRun(gallery, group)
                    else {
                        val fence = content.fence
                        val diagram = renderedFence(fence.language)
                        if (diagram != null) RenderedFence(diagram, fence.code, color, bodyStyle) {
                            CodeText(fence.code, fence.language, syntax = true, bar = true, disclosureKey = "code")
                        } else CodeText(fence.code, fence.language, syntax = true, bar = true, disclosureKey = "code")
                    }
                }
                is ChatMarkdownBlockContent.Card -> Unit
            }
            if (block.trailingSpacers > 0) {
                val after = with(LocalDensity.current) { (spacerPx * block.trailingSpacers).toDp() }
                Spacer(Modifier.height(after))
            }
        }
    }
}

@Composable
private fun DrawFormattedChatMarkdown(
    content: ChatMarkdownBlockContent.Formatted,
    bodyStyle: TextStyle,
    color: Color,
    gallery: ReplyGallery?,
    padding: MarkdownPadding,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val copy = rememberCopy()
    val copyWords: (String) -> Unit = remember(copy) { { words -> copy(words, null) } }
    val selecting = LocalSelectionAbove.current
    val codeInk = if (color == palette.ink) palette.replyCodeInk else Color.Unspecified
    // The parser tree has already been released. Only this row adapts its own compiled layout for the current theme.
    val node = remember(content.layout) { content.layout.rendererNode() }
    val state = remember(node, content.source, content.links) {
        MarkdownResult.Success(node, content.source, linksLookedUp = true, referenceLinkHandler = content.links)
    }
    val richInlines = rememberPreparedRichTextInlines(
        root = node, source = content.source, bodyStyle = bodyStyle, type = type, palette = palette,
        codeInk = codeInk, selecting = selecting, copy = copyWords,
    )
    val inlinePictures = rememberInlineReplyPictures(gallery, bodyStyle)
    val components = remember(color, bodyStyle, gallery) {
        markdownComponents(
            paragraph = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.paragraph) },
            heading1 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h1, contentChildType = MarkdownTokenTypes.ATX_CONTENT, isHeading = true) },
            heading2 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h2, contentChildType = MarkdownTokenTypes.ATX_CONTENT, isHeading = true) },
            heading3 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h3, contentChildType = MarkdownTokenTypes.ATX_CONTENT, isHeading = true) },
            heading4 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h4, contentChildType = MarkdownTokenTypes.ATX_CONTENT, isHeading = true) },
            heading5 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h5, contentChildType = MarkdownTokenTypes.ATX_CONTENT, isHeading = true) },
            heading6 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h6, contentChildType = MarkdownTokenTypes.ATX_CONTENT, isHeading = true) },
            setextHeading1 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h1, contentChildType = MarkdownTokenTypes.SETEXT_CONTENT, isHeading = true) },
            setextHeading2 = { model -> LinkAwareMarkdownText(model.content, model.node, model.typography.h2, contentChildType = MarkdownTokenTypes.SETEXT_CONTENT, isHeading = true) },
            orderedList = { model -> MarkdownOrderedList(model.content, model.node, depth = model.listDepth,
                markerModifier = { firstBaselineAligned().padding(end = 8.dp.dense) },
                listModifier = { firstBaselineAligned(Modifier.weight(1f)) }) },
            unorderedList = { model -> MarkdownBulletList(model.content, model.node, depth = model.listDepth,
                markerModifier = { firstBaselineAligned().padding(end = 8.dp.dense) },
                listModifier = { firstBaselineAligned(Modifier.weight(1f)) }) },
            table = { model -> ReadableMarkdownTable(model.content, model.node, model.typography.table,
                enabled = !LocalInPicture.current) },
            codeFence = { model ->
                val raw = model.content.substring(model.node.startOffset, model.node.endOffset)
                val group = gallery?.document?.picturesIn(raw)
                if (group != null) ReplyPictureRun(gallery, group) else MarkdownFence(raw, color, bodyStyle) {
                    // A card fence the hub's rules do not take as standalone (in a list or a quote): an example, drawn as
                    // code. Standalone ones have their own compiled card rows.
                    CodeText(it.code, it.language, syntax = true, bar = true, disclosureKey = "code:${model.node.startOffset}")
                }
            },
            codeBlock = { model ->
                CodeText(model.content.substring(model.node.startOffset, model.node.endOffset).trimIndent(),
                    bar = true, disclosureKey = "code:${model.node.startOffset}")
            },
            blockQuote = { model ->
                ReplyQuote(bodyStyle, disclosureKey = "quote:${model.node.startOffset}") { MarkdownBlockQuote(model.content, model.node) }
            },
        )
    }
    Markdown(
        state, modifier = Modifier.fillMaxWidth(), imageTransformer = rememberMathImages(color, bodyStyle, inlinePictures),
        annotator = richInlines.annotator, extendedSpans = richInlines.extendedSpans, inlineContent = richInlines.inlineContent,
        // Text grows at its measured size; the library's default spring trails each streamed line wrap.
        animations = markdownAnimations(animateTextSize = { this }),
        // A quote is ReplyQuote's card: the library's own bar and indent are off.
        dimens = markdownDimens(blockQuoteThickness = Dp(0f)),
        padding = padding,
        colors = markdownColor(text = color, codeBackground = palette.codeSurface,
            inlineCodeBackground = palette.inlineCodeFill, dividerColor = palette.line,
            tableBackground = palette.surface, darkTheme = palette.dark,
            highlightText = palette.ink, highlightBackground = palette.marker),
        typography = markdownTypography(h1 = type.largeTitle, h2 = type.title, h3 = type.headline,
            h4 = type.bodyStrong, h5 = type.callout, h6 = type.caption,
            text = bodyStyle, paragraph = bodyStyle, code = type.code, inlineCode = type.code,
            quote = type.callout.copy(color = palette.ink2), ordered = bodyStyle,
            bullet = bodyStyle, list = bodyStyle, table = bodyStyle, alertTitle = type.bodyStrong,
            textLink = TextLinkStyles(SpanStyle(color = palette.link, fontWeight = FontWeight.Medium, textDecoration = TextDecoration.Underline))),
        components = components,
        success = { parsed, elements, _ ->
            MarkdownElement(parsed.node, elements, parsed.content, includeSpacer = false)
        },
    )
}

/**
 * A code block with its caption ([language]) and "Copy", which says "Copied". [syntax]: [language] is a fence's language,
 * so the code is coloured by it (web highlights fenced blocks that name one, no guessing); tool output and inputs stay
 * plain. [bar]: a reply's block, as Telegram draws it (#2984): the caption and Copy in a title bar on top of the code.
 */
@Composable
internal fun CodeText(text: String, language: String = "", syntax: Boolean = false, bar: Boolean = false,
    disclosureKey: String? = null) {
    // In a picture the whole code shows, with nothing to tap (iOS's card theme).
    if (LocalInPicture.current) return CodeBody(text, language, syntax && language.isNotBlank())
    val disclosure = rememberReplyDisclosure(disclosureKey, text)
    val expanded = disclosure.open
    val preview = remember(text, expanded) { if (expanded) text else text.lineSequence().take(40).joinToString("\n") }
    val copy = rememberCopy()
    val palette = PersonaTheme.palette
    val colour = syntax && language.isNotBlank()
    val streaming = LocalReplyStreaming.current
    val terminalAction = rememberCodeBlockTerminalState(
        code = text,
        language = language,
        enabledForBlock = bar && syntax && !streaming,
    )
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(4.dp.dense)) {
        if (bar) CodeBody(preview, language, colour) {
            CodeBar(
                language = language,
                onCopy = { copy(text, null) },
                extraAction = terminalAction?.takeIf { it.visible }?.let { action ->
                    { PutInTerminalActionButton(busy = action.busy, onClick = action.onPut) }
                },
                notice = terminalAction?.notice?.let { activeNotice ->
                    {
                        PutInTerminalInlineNotice(
                            notice = activeNotice,
                            copyableText = terminalAction.copyableText,
                            onCopy = { value -> copy(value, null) },
                            onOpenTerminal = terminalAction.onOpenTerminalPicker,
                            onDismiss = terminalAction.onDismissNotice,
                        )
                    }
                },
            )
        }
        else {
            DisableSelection {
                InterfaceContent {
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                        Text(language, Modifier.weight(1f), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
                        JTextButton(stringResource(R.string.chat_content_copy), { copy(text, null) }, icon = PhIcons.Copy)
                    }
                }
            }
            CodeBody(preview, language, colour)
        }
        // buttons, not words
        DisableSelection {
            Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                if (preview.length < text.length) InterfaceContent { JTextButton(stringResource(R.string.chat_content_show_all), { disclosure.setOpen(true) }) }
                ReaderEntry(text, language.ifBlank { stringResource(R.string.chat_content_full_text) })
            }
        }
    }
}

/** True where messages are drawn into a picture (Share's card, [MessageShareCard]): code blocks lose their Copy bar and "Show all". */
internal val LocalInPicture = staticCompositionLocalOf { false }

/** A code block's code: links in it tappable, coloured by [language] when [colour]; [header] inside its box, on top. */
@Composable
private fun CodeBody(preview: String, language: String, colour: Boolean, header: (@Composable () -> Unit)? = null) {
    val palette = PersonaTheme.palette
    val hasLinks = remember(preview) { ChatLinks.matches(preview).isNotEmpty() }
    val base = if (hasLinks) chatLinkAnnotations(preview) else AnnotatedString(preview)
    val styled = if (colour) remember(base, language, palette) { CodeSyntax.highlight(base, language, palette) } else base
    JCodeBlock(styled, scrollHorizontally = hasLinks, header = header)
}

internal data class ChatImage(val session: SessionKey, val item: Item)

internal const val CHAT_IMAGE_MEMORY_BYTES = 96L * 1024 * 1024

fun chatImageLoader(context: android.content.Context, repository: ChatRepository, scope: String? = null): ImageLoader =
    scopedChatImageLoader(context, repository as? ChatLocalStorage, scope)

fun scopedChatImageLoader(context: android.content.Context, storage: ChatLocalStorage?, scope: String? = null): ImageLoader =
    ImageLoader.Builder(context)
        .memoryCache { coil3.memory.MemoryCache.Builder().maxSizeBytes(CHAT_IMAGE_MEMORY_BYTES).build() }
        .components {
            add(Keyer<ChatImage> { data, _ ->
                "${scope ?: storage?.localStorage?.value?.scope}/${data.session.path}/${data.item.id}"
            })
            add(object : Fetcher.Factory<ChatImage> {
                override fun create(data: ChatImage, options: Options, imageLoader: ImageLoader): Fetcher = object : Fetcher {
                    override suspend fun fetch() = withContext(Dispatchers.IO) {
                        val file = checkNotNull(storage) { "Scoped image storage is unavailable" }
                            .imageFile(data.session, data.item,
                                (options.size.width as? coil3.size.Dimension.Pixels)?.px ?: context.resources.displayMetrics.widthPixels,
                                (options.size.height as? coil3.size.Dimension.Pixels)?.px ?: context.resources.displayMetrics.heightPixels)
                        SourceFetchResult(ImageSource(file.toOkioPath(), FileSystem.SYSTEM), "image/png",
                            DataSource.DISK)
                    }
                }
            })
        }.build()

/**
 * A picture of the conversation (R5): it keeps its shape while it loads, at most [ChatPictureMaxHeight] tall; a tap opens
 * the image viewer on all the conversation's pictures, a failed one retries.
 */
@Composable
internal fun ChatPicture(session: SessionKey, item: Item, loader: ImageLoader, alignEnd: Boolean = false) {
    val image = item.image ?: return
    val actions = LocalChatRowActions.current
    val ratio = if ((image.width ?: 0) > 0 && (image.height ?: 0) > 0) image.width!!.toFloat() / image.height!! else null
    var failed by remember(item.id) { mutableStateOf(false) }
    var attempt by remember(item.id) { mutableIntStateOf(0) }
    val description = stringResource(R.string.chat_content_image)
    ChatPictureFrame(ratio, failed, onClick = actions?.let { rowActions -> { rowActions.openPicture(item) } },
        onRetry = { failed = false; attempt++ }, description = description, alignEnd = alignEnd) {
        key(attempt) {
            AsyncImage(ChatImage(session, item), description, imageLoader = loader,
                modifier = Modifier.fillMaxSize(), onError = { failed = true }, onSuccess = { failed = false })
        }
    }
}

/** [userImages] renders neighboring user-image rows in the same bubble; hide those rows with [imagesInUserBubble].
 * [workRunning] comes from the parent work group's live flag; [lastWorkStep] ends its timeline connector; [plan] is the
 * group's plan ([latestPlan]): its TodoWrite is the full plan card, with earlier updates retained as ordinary steps.
 * [waiting]: the turn waits on you ([turnWaitsOnYou]); a running work line then reads "Waiting for you".
 */
/** Collect a row's own stream inside this scope, so another delta cannot recompose its siblings. */
@Composable
private fun WithLiveText(item: Item, update: ChatTextUpdate?, live: StateFlow<String>?, streaming: Boolean,
    content: @Composable (ChatTextUpdate?) -> Unit) {
    val shown = when {
        update != null || live == null && !streaming -> update
        live == null -> ChatTextUpdate(item.text.orEmpty(), streaming = true)
        else -> {
            val text by live.collectAsStateWithLifecycle()
            ChatTextUpdate(text, streaming = true)
        }
    }
    content(shown)
}

private data class WholeReplyInput(val item: Item, val update: ChatTextUpdate?, val hideCloseout: Boolean)

@Composable
internal fun ChatLineContent(
    line: ChatLine, session: SessionKey, loader: ImageLoader, recordedDuration: Long?,
    onToggle: (String) -> Unit, onFold: (Item) -> Unit, folding: Set<String>, foldErrors: Map<String, String>,
    lastUserId: String? = null, onLastLine: (Int) -> Unit = {},
    onFullText: (Item) -> Unit,
    style: ChatRenderStyle = ChatRenderStyle.Agent,
    agentSession: persona.core.contracts.Session? = null,
    textUpdates: Map<String, ChatTextUpdate> = emptyMap(),
    liveText: Map<String, StateFlow<String>> = emptyMap(),
    streamingItemIds: Set<String> = emptySet(),
    userImages: List<Item> = emptyList(),
    imagesInUserBubble: Boolean = false,
    openingSource: (@Composable () -> Unit)? = null,
    workRunning: Boolean = false,
    lastWorkStep: Boolean = false,
    plan: LinePlan? = null,
    showSourceLabel: Boolean = true,
    waiting: Boolean = false,
    /** The reply whose closeout block the card above the transcript shows (#3612, [closeoutReplyId]); null: none. */
    closeoutReply: String? = null,
    /** The main conversation folds its background rounds (#4314): a scheduled task's or follow-up's prompt is never shown. */
    hideTaskPrompts: Boolean = false,
    /** This line is the turn's error and the hub named its fix ([TurnErrorFix]): an answer, a notice or an API error draws the card. */
    turnFix: TurnErrorFix? = null,
    /** The session's launcher, named in the card's title when known. */
    turnLauncher: String? = null,
    /** Opens the session's terminal: the live work line's mark on Glass ([ChatTerminalPlaces.onWorkLine]). */
    onTerminal: (() -> Unit)? = null,
    /** A work group's attached views are already shown above its expanded steps. */
    showToolViews: Boolean = true,
    supervisionActivity: persona.core.domain.tasks.SupervisionActivity? = null,
    holdWholeReply: Boolean = false,
    awaitingApprovalSteps: Set<String> = LocalChatAwaitingApprovalSteps.current,
) {
    val res = LocalResources.current
    val compactAction = LocalChatRowActions.current?.compactResend?.takeIf { it.lineId == line.id }
    if (compactAction != null && line is ChatLine.Row && (line.row.type == "reply" || line.row.type == "notice")) {
        val rowItem = line.row.item
        if (rowItem != null) {
            val raw = rowItem.item.text.orEmpty()
            val synthetic = ChatLine.ApiError(
                item = rowItem,
                info = persona.core.domain.lines.ApiErrorInfo(
                    status = null,
                    reason = persona.core.contracts.CoreText.of(
                        if (compactAction.kind == persona.core.domain.lines.CONTEXT_TOO_LONG_CODE) {
                            persona.core.contracts.CoreText.Key.ApiContextTooLong
                        } else {
                            persona.core.contracts.CoreText.Key.ApiImagesTooLarge
                        },
                    ),
                    transient = false,
                    requestId = null,
                    session = null,
                    raw = raw,
                    code = compactAction.kind,
                ),
                count = 1,
            )
            return ApiErrorLine(synthetic)
        }
    }
    if (turnFix != null) {
        val raw = when {
            line is ChatLine.ApiError -> line.info.raw
            line is ChatLine.Row && (line.row.type == "reply" || line.row.type == "notice") -> line.row.item?.item?.text
            else -> null
        }
        if (raw != null || line is ChatLine.ApiError) {
            val retry = LocalChatRowActions.current?.takeIf { it.retryLineId == line.id }?.onRetry
            return TurnErrorFixCard(turnFix, raw, turnLauncher, retry)
        }
    }
    val content: @Composable () -> Unit = { when (line) {
        is ChatLine.Row -> when (line.row.type) {
            "user" -> line.row.item?.item?.let { item ->
                val injected = line.row.item?.injected
                val source = persona.core.domain.sourceOf(item)
                val sendFlight = LocalChatSendFlight.current
                val flightBounds = if (sendFlight?.isTargetHidden(item.clientMsgId) == true) {
                    Modifier.sendFlightTargetBounds(sendFlight, item.clientMsgId)
                } else {
                    Modifier
                }
                when {
                    injected?.kind == "extension_event" -> ExtensionEventStrip(line.row.id, injected, showDetail = !hideTaskPrompts)
                    supervisionActivity != null -> SupervisionActivityInput(supervisionActivity,
                        onToggle = { onToggle(line.id) }, images = userPictures(userImages, session, loader))
                    source != null -> SourceMessage(item, source, showSourceLabel, textUpdates[item.id],
                        images = userPictures(userImages, session, loader), hidePrompt = hideTaskPrompts)
                    injected != null -> InjectedLine(line.row.id, injected, showDetail = !hideTaskPrompts)
                    // A BotMux message: as written in Lark while the chat decodes (BotmuxMessages.kt)
                    item.botmux != null -> BotmuxUserMessage(item, userImages.isNotEmpty()) { shown ->
                        MergedUserBubble(listOf(shown), if (shown === item) textUpdates else emptyMap(), onLastLine.takeIf { line.row.id == lastUserId },
                            images = userPictures(userImages, session, loader), isLatest = line.row.id == lastUserId,
                            openingSource = openingSource, bubbleModifier = flightBounds)
                    }
                    else -> MergedUserBubble(listOf(item), textUpdates, onLastLine.takeIf { line.row.id == lastUserId },
                        images = userPictures(userImages, session, loader), isLatest = line.row.id == lastUserId,
                        openingSource = openingSource, bubbleModifier = flightBounds)
                }
            }
            "reply" -> line.row.item?.item?.takeUnless { botmuxSentinelHidden(it, agentSession) }?.let { item ->
                WithLiveText(item, textUpdates[item.id], liveText[item.id], item.id in streamingItemIds) { update ->
                    val current = WholeReplyInput(item, update, closeoutReply == line.row.id && update?.streaming != true)
                    var previous by remember(item.id) { mutableStateOf(current) }
                    // Reverse layout anchors the bottom of a whole item. Until its blocks are ready, changing its
                    // height underneath a reader would move the words they are reading.
                    val (shownItem, shownUpdate, hideCloseout) = if (holdWholeReply) previous else current
                    if (!holdWholeReply) SideEffect { previous = current }
                    // only the block goes; a reply that said nothing else is not drawn at all
                    if (!hideCloseout || !onlyCloseout(shownUpdate?.text ?: shownItem.text, cut = shownItem.fullSize != null)) {
                        CompositionLocalProvider(LocalHoldWholeReply provides holdWholeReply) {
                            MessageContent(shownItem, false, shownUpdate, boxed = true, hideCloseout = hideCloseout) { target ->
                                val isLiveReply = shownUpdate?.streaming == true || LocalLiveAnswerId.current == shownItem.id
                                if (!isLiveReply && !LocalInPicture.current) {
                                    LocalReplyModels.current[shownItem.id]?.let { rm ->
                                        ReplyModelLabel(model = rm, anchorId = shownItem.id)
                                    }
                                }
                                ReplyActionFooter(shownItem, target, streaming = shownUpdate?.streaming == true,
                                    usage = LocalReplyUsage.current[shownItem.id])
                            }
                        }
                    }
                }
            }
            "thinking" -> if (!style.hidesThoughts()) ThoughtContent(line.row.item?.text.orEmpty(), line.id, style.collapseThoughts)
            "image" -> line.row.item?.item?.let { ChatPicture(session, it, loader) }
            "recap" -> line.row.item?.item?.let { RecapLine(listOf(it)) }
            else -> line.row.item?.item?.refusal?.let { RefusalNotice(it) }
                ?: line.row.item?.compaction?.let { WrappingTimelineMark(it.label.text()) }
                ?: line.row.item?.takeIf { it.task != null }?.let { TaskNoteLine(it, last = true, onFullText = onFullText) }
                ?: ChatSystemLine(line.row.item?.text.orEmpty(), line.row.item?.task?.failed == true)
        }
        is ChatLine.Recaps -> RecapLine(line.items.map { it.item })
        is ChatLine.Viewed -> ViewedImagesRow(line.images, session, loader)
        is ChatLine.BotmuxReplies -> BotmuxRepliesLine(line)
        is ChatLine.ModeChange -> ModeChangeDivider(line.change, agentSession)
        is ChatLine.EngineChanged -> EngineChangeDivider(line.change)
        is ChatLine.Collaboration -> CollaborationRoleRow(line, onToggle)
        // Glass: where the replies' model changed (#5055, ModelChanges.mark), as the transcript names both.
        is ChatLine.ModelChange -> {
            val from = persona.core.domain.lines.ModelChanges.replyModelName(line.from)
            val to = persona.core.domain.lines.ModelChanges.replyModelName(line.to)
            persona.core.designsystem.JModelChangeDivider("$from → $to", res.getString(R.string.chat_model_changed, from, to))
        }
        is ChatLine.Extra -> {
            val round = line.payload as? persona.core.domain.tasks.BackgroundRound
            val unifiedGroup = line.payload as? persona.core.domain.tasks.UnifiedBackgroundGroup
            val serverBackground = line.payload as? persona.core.domain.tasks.UnifiedFoldMember.ServerFold
            when {
                unifiedGroup != null -> UnifiedBackgroundGroupLine(unifiedGroup, onToggle)
                serverBackground != null -> ServerBackgroundFoldLine(
                    member = serverBackground,
                    loading = serverBackground.id in folding,
                    error = foldErrors[serverBackground.id],
                    onExpand = { onFold(serverBackground.foldItem) },
                )
                round != null && supervisionActivity != null ->
                    SupervisionActivityHeader(supervisionActivity, summary = round.summary, onToggle = { onToggle(round.id) })
                round != null -> BackgroundRoundLine(round, onToggle)
                else -> AssistantExtraLine(line.payload, LocalAssistantTaskHost.current)
            }
        }
        is ChatLine.ApiError -> WithLiveText(line.item.item, textUpdates[line.item.id],
            liveText[line.item.id], line.item.id in streamingItemIds) { update ->
            if (update == null) ApiErrorLine(line)
            else {
                val text = update.text
                ApiErrorLine(line.copy(item = line.item.copy(item = line.item.item.copy(text = text)),
                    info = persona.core.domain.lines.ApiErrorInfo.parse(text) ?: line.info))
            }
        }
        is ChatLine.UserImages -> if (!imagesInUserBubble) {
            val first = line.images.firstOrNull()?.item
            val imageTarget = first?.let {
                MessageTarget(
                    id = it.id,
                    text = "",
                    user = true,
                    editText = "",
                    time = it.ts,
                    starItem = it,
                    hasImages = true,
                    imageOnly = true,
                )
            }
            UserBubbleFrame(Modifier.messageMenu(imageTarget), footer = openingSource) {
                line.images.forEach { ChatPicture(session, it.item, loader, alignEnd = true) }
            }
        }
        is ChatLine.Work -> Column(Modifier.fillMaxWidth()) {
            // Every style uses the live ticking WorkGroup across Agent and Assistant conversations (#4339 C13).
            // Waiting on you, the turn stays the live one (it folds and opens as while it runs), but its line says it
            // waits: no "Working", no clock, no spinner, as the header says "Waiting for you".
            val hasAwaitingApproval = awaitingApprovalSteps.isNotEmpty() &&
                line.steps.any { it is WorkItem.Tool && it.call.id in awaitingApprovalSteps }
            val waits = (waiting && line.live) || hasAwaitingApproval
            val agents = LocalChatSubagents.current?.agents.orEmpty()
            val answered = LocalChatAnsweredCalls.current
            val taskIndex = LocalChatTaskIndex.current
            val working = remember(agents, answered, taskIndex) {
                if (answered == null) 0 else agentsWorking(agents.values, answered, taskIndex)
            }
            val workingLabel = if (style == ChatRenderStyle.Assistant && line.live && !waits && working > 0)
                pluralStringResource(R.plurals.chat_work_subagents_working, working, working) else null
            val now by rememberNow(1_000, enabled = line.live && !waits)
            WorkGroup(workSummary(res, line, recordedDuration, now.takeIf { line.live }, waiting = waits, names = LocalToolNames.current,
                awaitingSteps = awaitingApprovalSteps), line.open,
                { onToggle(line.id) }, running = line.live && !waits,
                trailing = if (workingLabel != null) ({ Text(workingLabel) }) else null,
                spokenTrailing = workingLabel,
                onTerminal = onTerminal?.takeIf { ChatTerminalPlaces.onWorkLine(line.live, PersonaTheme.style) },
                terminalLabel = stringResource(R.string.chat_screen_open_terminal)) {}
            if (!line.live && !LocalInPicture.current) {
                LocalReplyModels.current[line.id]?.let { rm ->
                    ReplyModelLabel(model = rm, anchorId = line.id)
                }
            }
        }
        // Every open step sits on the work line's rail, the plan and its items too (Glass, iOS's timeline, #4339 C5).
        is ChatLine.Step -> Box(Modifier.fillMaxWidth().workRail(lastWorkStep)) {
            WorkStep(line.step, session, loader, onFold, folding, foldErrors, onFullText, style, textUpdates,
                liveText, streamingItemIds, workRunning, lastWorkStep, plan, awaitingApprovalSteps)
        }
        is ChatLine.End -> TimelineMark(pluralStringResource(R.plurals.chat_content_collapse_steps, line.count, line.count),
            Modifier.heightIn(min = 44.dp.row).clickable(role = Role.Button) { onToggle(line.groupId) })
        is ChatLine.Wakes -> ChatSystemLine(pluralStringResource(R.plurals.chat_content_wakes, line.turn.wakes.size, line.turn.wakes.size))
        is ChatLine.EmptyResponse -> EmptyResponseRow(line)
    } }
    val blocks = LocalViewBlocks.current
    val views = remember(line, showToolViews) { if (showToolViews) line.toolViews() else emptyList() }
    if (blocks == null || views.isEmpty()) content()
    else Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        content()
        for (view in views) DisableSelection { InterfaceContent { blocks.toolView(view) } }
    }
}

/** Persona's thoughts stay expandable inside the work line across every style (Glass, Brief, Board). */
@Composable
private fun ChatRenderStyle.hidesThoughts(): Boolean = false

/**
 * Whether a compact work fold has any step that would render when expanded.
 */
internal fun ChatLine.Work.hasVisibleCompactSteps(hidesThoughts: Boolean): Boolean = steps.any { step ->
    when (step) {
        is WorkItem.Tool, is WorkItem.Narration, is WorkItem.Folded -> true
        is WorkItem.Thought -> !hidesThoughts || step.item.kind != "thinking"
    }
}

/**
 * One muted line that opens and closes what it stands for: the work summary, a folded background round (#4314). [leading]:
 * an icon after the caret (a folded card review's eye).
 */
@Composable
internal fun AssistantFoldLine(label: String, open: Boolean, modifier: Modifier = Modifier, onToggle: () -> Unit, active: Boolean = false,
    leading: persona.core.designsystem.icons.PhIcon? = null, supporting: String? = null) {
    val state = stringResource(if (open) R.string.chat_tasks_expanded else R.string.chat_tasks_collapsed)
    val spokenLabel = supporting?.let { "$label. $it" } ?: label
    val spoken = stringResource(persona.core.designsystem.R.string.designsystem_with_state, spokenLabel, state)
    Row(modifier.fillMaxWidth().clickable(role = Role.Button, onClick = onToggle)
        .then(Modifier.semantics { stateDescription = state; contentDescription = spoken })
        .padding(vertical = Tokens.Space.s), verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        if (active) JSpinner(Modifier.size(Tokens.Space.m), color = PersonaTheme.palette.ink3, stroke = SpinnerTokens.compactStroke)
        JIcon(if (open) PhIcons.CaretDown else PhIcons.CaretRight, decorative = true,
            size = Tokens.Space.m, tint = PersonaTheme.palette.ink3)
        if (leading != null) JIcon(leading, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3)
        if (supporting == null) {
            Text(label, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
        } else {
            Column {
                Text(label, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
                Text(supporting, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
                    maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}

@Composable
internal fun FoldLoadErrorRow(message: String, onRetry: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JIcon(PersonaIcons.error, null, size = Tokens.Space.m, tint = PersonaTheme.palette.cautionText, decorative = true)
        Text(message, style = PersonaTheme.type.caption, color = PersonaTheme.palette.cautionText, modifier = Modifier.weight(1f))
        JTextButton(stringResource(R.string.chat_failure_retry), onClick = onRetry)
    }
}

@Composable
private fun WorkStep(step: WorkItem, session: SessionKey, loader: ImageLoader, onFold: (Item) -> Unit,
    folding: Set<String>, errors: Map<String, String>, onFullText: (Item) -> Unit,
    style: ChatRenderStyle, textUpdates: Map<String, ChatTextUpdate>, liveText: Map<String, StateFlow<String>>,
    streamingItemIds: Set<String>, running: Boolean, last: Boolean, plan: LinePlan? = null,
    awaitingApprovalSteps: Set<String> = emptySet()) {
    when (step) {
        is WorkItem.Folded -> {
            val item = step.item.item
            val loading = item.id in folding
            val error = errors[item.id]
            if (!loading && error != null) {
                FoldLoadErrorRow(
                    message = error.ifBlank { stringResource(R.string.chat_content_load_failed) },
                    onRetry = { onFold(item) },
                )
            } else {
                WorkGroup(
                    summary = if (loading) pluralStringResource(R.plurals.chat_content_loading_steps, step.stepCount(), step.stepCount())
                        else pluralStringResource(R.plurals.chat_work_done_steps, step.stepCount(), step.stepCount()),
                    expanded = false, onToggle = { if (!loading) onFold(item) }, running = loading,
                ) {}
            }
        }
        is WorkItem.Tool -> {
            val call = step.call
            // A dispatch attempt stays under the work summary as a role disclosure (web #29768); a successful spawn
            // was already lifted out as a standalone card.
            if (LocalCollaborationRoles.current != null && CollaborationCalls.role(call) != null) {
                CollaborationAttemptRow(call, live = running)
                return
            }
            // A Workflow call whose run the session lists draws the run's card (#3435); otherwise the row it always was.
            if (call.name == "Workflow") LocalChatWorkflows.current?.let { workflows ->
                call.use.item.toolUseId?.let(workflows.runs::get)?.let { run ->
                    Column {
                        JWorkflowCallCard(run, folds = workflows.folds, onOpenAgent = workflows.open)
                        workflows.openBackground?.let { open ->
                            JTextButton(stringResource(R.string.chat_background_open_workflow), onClick = { open(run) })
                        }
                    }
                    return
                }
            }
            // Every style draws a subagent as its task card, running or done (#5045, DESIGN_SYSTEM.md 4.7 "Task cards").
            if (Subagents.isAgent(call)) {
                SubagentCard(call, live = running, assistant = style == ChatRenderStyle.Assistant)
                return
            }
            var open by remember(call.id) { mutableStateOf(false) }
            // Tool details fade in place (ToolViews.swift:564, ChatPin.swift:707-726). TodoWrite does not: it is the plan bar.
            val detailEdge = rememberOpenEdge(call.id)
            val detailRevealing = detailEdge.revealing(open)
            val diff = remember(call.use.item) { toolDiff(call.use.item) }
            val todos = remember(call.use.item) { todoEntries(call.use.item) }
            val searchItem = LocalChatSearchItem.current
            LaunchedEffect(searchItem) {
                if (searchItem != null && (searchItem == call.use.id || call.results.any { it.id == searchItem })) {
                    open = true
                }
            }
            if (todos != null && !style.compactToolSummary && plan?.id == call.id) {
                PlanStep(plan, running)
                return
            }
            val presentation = toolPresentation(LocalResources.current, call.use.item, LocalToolNames.current)
            val taskBadge = if (call.results.any { it.task?.kind == "agent" })
                LocalChatTaskIndex.current.badge(call.use.item.toolUseId, concise = true)?.text?.text() else null
            val awaitingApproval = call.id in awaitingApprovalSteps
            val approvalDenied = !awaitingApproval && call.isApprovalDenied()
            val stepState = when {
                awaitingApproval -> WorkState.Waiting
                approvalDenied -> WorkState.Denied
                call.failed -> WorkState.Failed
                running && call.running -> WorkState.Running
                call.running -> WorkState.Waiting
                else -> WorkState.Done
            }
            val approvalStatusLabel = when {
                awaitingApproval -> stringResource(R.string.chat_approval_step_waiting)
                approvalDenied -> stringResource(R.string.chat_approval_step_declined)
                else -> null
            }
            val stepModifier = Modifier.testTag("work-step-${call.id}").let { base ->
                if (approvalStatusLabel != null) base.semantics { stateDescription = approvalStatusLabel } else base
            }
            Column(Modifier.fillMaxWidth()) {
                // A named tool with nothing to name ("Read agent chat") is its title already: no verb tag saying it twice.
                TimelineStep(toolCategory(call.name), presentation.title, modifier = stepModifier,
                    verb = presentation.verb.takeUnless { it == presentation.title },
                    detail = listOfNotNull(
                        presentation.detail,
                        approvalStatusLabel ?: taskBadge ?: if (call.running) {
                            stringResource(if (running) R.string.chat_content_tool_running else R.string.chat_content_tool_no_result)
                        } else null,
                    ).joinToString(stringResource(R.string.chat_status_clause_separator)).ifBlank { null },
                    state = stepState,
                    last = last, mono = presentation.mono, added = diff?.added ?: 0, removed = diff?.removed ?: 0,
                    onClick = { open = !open })
                if (todos != null) Box(Modifier.workDetail()) { TodoList(todos, !awaitingApproval && call.failed) }
                if (call.name == "Task" || call.name == "Agent") SubagentEntry(call.use.item.toolUseId)
                if (!awaitingApproval && (call.failed || approvalDenied) && !open && call.result?.task?.kind != "agent") call.result?.text?.takeIf { it.isNotBlank() }?.let {
                    Text(it, Modifier.workDetail(), maxLines = 3, overflow = TextOverflow.Ellipsis,
                        color = if (approvalDenied) PersonaTheme.palette.ink2 else PersonaTheme.palette.danger.text,
                        style = PersonaTheme.type.caption)
                }
                // Right of the rail on Glass, under the step's words (iOS's timeline, `detailLeading`).
                if (open) Column(Modifier.unfolding(detailRevealing).fillMaxWidth().workDetail(Tokens.Space.m),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                    // A tool that operates a computer says its steps in words across every style (iOS ComputerToolDetail).
                    val computer = persona.core.domain.ComputerSteps.isComputerTool(call.name)
                    if (diff != null) {
                        toolPath(call.use.item)?.let { DiffHeader(it, diff.added, diff.removed) }
                        DiffView(diff, call.id)
                    } else if (computer) ComputerToolDetail(call, session, loader)
                    else if (todos == null) ToolInputDetail(call.use.item, call.result?.item)
                    // A truncated output opens in full from "Raw output" below. An edit's own result only says it worked; an
                    // answered ask_user's result repeats the ticked choices above in the model's words (iOS ToolViews).
                    val agentReports = call.results.any { it.task?.kind == "agent" }
                    if (agentReports) {
                        call.results.forEachIndexed { index, report ->
                            val result = report.item
                            val body = if (report.kind == "tool_result") result.text?.takeIf(String::isNotBlank) ?: report.task?.detail
                                else report.task?.detail
                            // A launch receipt and a status-only notification are lifecycle evidence, not reports.
                            if (!body.isNullOrBlank() && !TaskIndex.isLaunchReceipt(body)) {
                                if (report.task != null) TaskNoteLine(report, last = index == call.results.lastIndex, onFullText = onFullText)
                                else {
                                    CodeText(body, stringResource(R.string.chat_content_output))
                                    ToolReaderActions(null, body, result.takeIf { it.fullSize != null }?.let { { onFullText(it) } })
                                }
                            }
                        }
                    } else call.result?.item?.let { result ->
                        if (!computer && todos == null && (diff == null || call.failed || approvalDenied) && (!PersonaTools.isAskUser(call.name) || call.failed || approvalDenied))
                            CodeText(result.text.orEmpty(), stringResource(R.string.chat_content_output))
                    }
                    // A dev server saying where it listens (docs/operations/ports.md).
                    if (call.name == "Bash") call.result?.text?.let { PortBadges(it) }
                    if (!computer) call.images.forEach { ChatPicture(session, it.item, loader) }
                    ToolReaderActions(call.use.item.toolInput?.toString(), call.result?.text?.takeUnless { agentReports },
                        call.result?.item?.takeIf { !agentReports && it.fullSize != null }?.let { result -> { onFullText(result) } },
                        rawInput = !drawsRawInput(call.use.item))
                }
            }
        }

        is WorkItem.Narration -> WithLiveText(step.item.item, textUpdates[step.item.item.id],
            liveText[step.item.item.id], step.item.item.id in streamingItemIds) { update ->
            MessageContent(step.item.item, false, update)
        }
        is WorkItem.Thought -> if (step.item.kind == "thinking") {
            if (!style.hidesThoughts()) WithLiveText(step.item.item, textUpdates[step.item.id],
                liveText[step.item.id], step.item.id in streamingItemIds) { update ->
                ThoughtContent(update?.text ?: step.item.text.orEmpty(), step.item.id, style.collapseThoughts, last)
            }
        }
        else step.item.compaction?.let { WrappingTimelineMark(it.label.text()) }
            ?: step.item.takeIf { it.task != null }?.let { TaskNoteLine(it, last, onFullText) }
            ?: ChatSystemLine(step.item.task?.detail ?: step.item.text.orEmpty(), step.item.task?.failed == true)
    }
}

/** A work line's plan as the plan card (web #1990): the step it is on, Step N/M, the list. [nested]: inside a work group's card. */
@Composable
private fun PlanStep(plan: LinePlan, running: Boolean, nested: Boolean = false) {
    val progress = remember(plan.todos) { planProgress(plan.todos) }
    val items = remember(plan.todos) {
        plan.todos.map { it.content to when (it.status) {
            "completed" -> PlanItemState.Done
            "in_progress" -> PlanItemState.Active
            else -> PlanItemState.Pending
        } }
    }
    PlanCard(items, progress.current, progress.step, live = running, nested = nested, note = if (plan.failed) stringResource(R.string.chat_content_plan_failed) else null)
}

/** The pictures shown inside a user bubble, or null when there are none (a message of only contexts has no bubble). */
private fun userPictures(images: List<Item>, session: SessionKey, loader: ImageLoader): (@Composable () -> Unit)? =
    if (images.isEmpty()) null else ({ images.forEach { image -> ChatPicture(session, image, loader, alignEnd = true) } })

/**
 * A message not in the transcript yet (the outbox): its status line has the delivery actions; with its [pending] state its long
 * press opens the menu for a message not sent ("Copy", "Select", "Share", "Delete"), without one none.
 */
@Composable
internal fun UserBubble(text: String, id: String = "pending", pending: persona.core.contracts.api.DeliveryState? = null,
    faded: Boolean = false, leading: (@Composable () -> Unit)? = null, bubbleModifier: Modifier = Modifier) {
    MergedUserBubble(listOf(Item(id, role = "user", kind = "text", text = text)), menu = pending != null, pending = pending,
        faded = faded, leading = leading, bubbleModifier = bubbleModifier)
}

@Composable
internal fun ChatSystemLine(text: String, failed: Boolean = false) {
    Row(Modifier.fillMaxWidth().padding(vertical = 4.dp.dense), horizontalArrangement = Arrangement.spacedBy(6.dp.dense),
        verticalAlignment = Alignment.Top) {
        JIcon(if (failed) PhIcons.WarningCircle else PhIcons.Info, null, size = 16.dp,
            tint = if (failed) PersonaTheme.palette.danger.text else PersonaTheme.palette.ink2)
        ChatLinkText(text, style = PersonaTheme.type.caption.copy(color = if (failed) PersonaTheme.palette.danger.text else PersonaTheme.palette.ink2))
    }
}
