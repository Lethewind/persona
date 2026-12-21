package persona.feature.chat

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.net.Uri
import androidx.core.content.FileProvider
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.encodeToString
import kotlinx.serialization.decodeFromString
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.ImageLimits
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.DraftKey
import persona.core.contracts.api.DraftAttachment
import persona.core.contracts.JsonCodec
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.DraftUploadState
import java.io.File

/**
 * #35106: long pictures go as ordered slices at their own short side. Covers the slicing math (threshold, ranges,
 * overlap, last slice), the budget steps (quality, then width, then a prefix with a notice), the composer's accounting
 * and message, real slices of a made-up 1080 × 8400 screenshot, and ordinary pictures left exactly as before.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35])
class LongImageSlicesTest {
    private val context = ApplicationProvider.getApplicationContext<Context>()
    private val created = mutableListOf<File>()

    @Before fun setUpProvider() = useChatFileProvider(context)

    @After fun cleanUp() = created.forEach(File::delete)

    // --- threshold (#36170, exact parity with web shouldSlice) ---

    @Test fun threeReadabilityGatesMatchTheWebParityTable() {
        // Not sliced: moderate diagrams, moderately tall captures, and a narrow strip under the gain floor.
        val notSliced = listOf(
            1800 to 850, 2000 to 900, 2560 to 1080, 3200 to 1200,
            1080 to 2400, 1080 to 2600, 400 to 2000,
        )
        notSliced.forEach { (w, h) -> assertNull("$w × $h must stay whole", longImageShortSide(w, h, 1600)) }

        // Sliced, with the short side the slices use and the overlap-aware range count at s0.
        val sliced = listOf(
            Triple(1080, 3000, 2),
            Triple(1080, 8400, 6),
            Triple(2160, 6000, 3),
            Triple(4000, 1000, 3),
            Triple(400, 3200, 3),
        )
        sliced.forEach { (w, h, count) ->
            val side = checkNotNull(longImageShortSide(w, h, 1600)) { "$w × $h must be sliced" }
            val short = minOf(w, h)
            val long = maxOf(w, h)
            assertEquals("s0 for $w × $h", minOf(short, 1600), side)
            assertEquals("$w × $h range count", count, sliceRanges(long, short, 1600, side).size)
        }
    }

    @Test fun aspectGateIsExactlyTwoPointFiveTallAndThreeWide() {
        // Tall at a smaller maxSide so the 600 px gate does not bind first: exactly 2.5:1 stays whole.
        assertNull("exactly 2.5:1 tall is not past it", longImageShortSide(1000, 2500, 1200))
        assertEquals(1000, longImageShortSide(1000, 2501, 1200))
        // Wide at maxSide 1600: exactly 3:1 stays whole, one more pixel cuts.
        assertNull("exactly 3:1 wide is not past it", longImageShortSide(3000, 1000, 1600))
        assertEquals(1000, longImageShortSide(3001, 1000, 1600))
    }

    @Test fun wholeImageReadabilityGateIsExactly600ShortSide() {
        // 1080 × 2880 scales the whole picture to 1600 long, i.e. exactly 600 px short: it stays intact.
        assertNull("short side exactly 600 is readable", longImageShortSide(1080, 2880, 1600))
        assertEquals(1080, longImageShortSide(1080, 2881, 1600))
    }

    @Test fun minimumGainGateIsExactlyOneAndAHalfMaxSide() {
        // A 400 px-wide strip: 2399 long is below the 2400 px gain floor; 2400 is exactly 1.5 × 1600 and cuts.
        assertNull("1601–2399 scaled-long band stays whole", longImageShortSide(400, 2399, 1600))
        assertEquals(400, longImageShortSide(400, 2400, 1600))
    }

    @Test fun ordinaryPhotosAndBadGeometryAreNotSliced() {
        assertNull("a 4:3 photo is ordinary", longImageShortSide(4000, 3000, 1600))
        assertNull("a 16:9 photo is ordinary", longImageShortSide(1920, 1080, 1600))
        assertNull("a 2.16:1 phone screenshot is under the tall 2.5 gate", longImageShortSide(1170, 2532, 1600))
        assertNull("a long strip already within max_side goes whole", longImageShortSide(600, 1500, 1600))
        assertNull(longImageShortSide(0, 5000, 1600))
        assertNull(longImageShortSide(1080, 8400, 0))
    }

    // --- ranges ---

    @Test fun aTallScreenshotBecomesEqualSlicesWithOverlapAndTheLastEndingAtTheBottom() {
        val ranges = sliceRanges(8400, 1080, 1600, 1080)
        assertEquals(listOf(0, 1552, 3104, 4656, 6208, 6800), ranges.map { it.start })
        assertTrue(ranges.all { it.length == 1600 })
        assertEquals(8400, ranges.last().start + ranges.last().length)
        ranges.zipWithNext().forEach { (a, b) -> assertTrue("overlap ≥ 48", a.start + a.length - b.start >= 48) }
    }

    @Test fun narrowerSlicesCoverMoreOfThePictureEach() {
        // At 720 px across, a slice covers 2400 source rows (1600 output) and shares 72 (48 output).
        val ranges = sliceRanges(8400, 1080, 1600, 720)
        assertEquals(listOf(0, 2328, 4656, 6000), ranges.map { it.start })
        assertTrue(ranges.all { it.length == 2400 })
    }

    @Test fun rangesCoverEveryPixelInOrderWithTheOverlapAndNoSpareSlice() {
        for (short in listOf(300, 720, 1080, 1440, 2000)) for (long in listOf(2200, 3201, 4800, 8400, 12345, 30000)) {
            for (target in listOf(minOf(short, 1600), maxOf(1, minOf(short, 720)))) {
                val ranges = sliceRanges(long, short, 1600, target)
                val full = (1600L * short / target).toInt()
                val shared = ((48L * short + target - 1) / target).toInt()
                assertEquals(0, ranges.first().start)
                assertEquals(long, ranges.last().start + ranges.last().length)
                assertTrue(ranges.all { it.length == minOf(full, long) })
                ranges.zipWithNext().forEach { (a, b) ->
                    assertTrue("in order", b.start > a.start)
                    assertTrue("overlap ≥ $shared for $short×$long@$target", a.start + a.length - b.start >= shared)
                }
                if (ranges.size > 1) {
                    // One slice fewer could not reach the end at the same step.
                    val step = full - shared
                    assertTrue((ranges.size - 2) * step + full < long)
                }
            }
        }
    }

    @Test fun aPictureWithinOneSliceIsOneRange() {
        assertEquals(listOf(SliceRange(0, 1500)), sliceRanges(1500, 1080, 1600, 1080))
    }

    // --- budget steps ---

    @Test fun stepsLowerQualityThenWidthButNeverBelow720() {
        assertEquals(listOf(SliceStep(1080, 75), SliceStep(1080, 60), SliceStep(864, 60), SliceStep(720, 60)), sliceSteps(1080))
        assertEquals(listOf(SliceStep(800, 75), SliceStep(800, 60), SliceStep(720, 60)), sliceSteps(800))
        assertEquals(listOf(SliceStep(720, 75), SliceStep(720, 60)), sliceSteps(720))
        assertEquals("a narrow strip keeps its width", listOf(SliceStep(500, 75), SliceStep(500, 60)), sliceSteps(500))
    }

    private val geometry = PictureGeometry(1080, 8400, regions = true)
    private fun count(step: SliceStep) = pictureSliceRanges(geometry, 1600, step).size
    /** Fake JPEG sizes: wider and higher quality slices are bigger; returns at most [limit] slices. */
    private fun fakeMeasure(limit: Int, measured: MutableList<SliceStep> = mutableListOf()): (SliceStep) -> List<Long> = { step ->
        measured += step
        List(minOf(count(step), limit)) { step.shortSide * step.quality * 10L }
    }

    @Test fun everythingFitsAtTheFirstStep() {
        val plan = planLongImage(1080, ImageLimits.Standard, countRoom = 20, byteRoom = 30L shl 20, ::count, fakeMeasure(20))
        assertEquals(LongImageSlices(1080, 75, 6, 6), plan.slices)
        assertEquals(6, plan.bytes.size)
    }

    @Test fun tightBytesLowerQualityFirstThenWidth() {
        val q75 = ImageLimits.base64Bytes(1080 * 75 * 10L) * 6
        val q60 = ImageLimits.base64Bytes(1080 * 60 * 10L) * 6
        val quality = planLongImage(1080, ImageLimits.Standard, 20, q75 - 1, ::count, fakeMeasure(20))
        assertEquals(SliceStep(1080, 60), quality.slices?.let { SliceStep(it.shortSide, it.quality) })
        val width = planLongImage(1080, ImageLimits.Standard, 20, q60 - 1, ::count, fakeMeasure(20))
        assertEquals(864, width.slices?.shortSide)
        assertEquals(60, width.slices?.quality)
        assertFalse(width.slices!!.partial)
    }

    @Test fun tightCountSkipsStepsWithTooManySlicesWithoutEncodingThem() {
        val measured = mutableListOf<SliceStep>()
        val plan = planLongImage(1080, ImageLimits.Standard, countRoom = 4, byteRoom = 30L shl 20, ::count, fakeMeasure(4, measured))
        assertEquals(LongImageSlices(720, 60, 4, 4), plan.slices)
        assertEquals(listOf(SliceStep(720, 60)), measured)
    }

    @Test fun whenNothingFitsOnlyTheFirstSlicesGoAndThePlanSaysSo() {
        val plan = planLongImage(1080, ImageLimits.Standard, countRoom = 2, byteRoom = 30L shl 20, ::count, fakeMeasure(2))
        assertEquals(LongImageSlices(720, 60, 2, 4), plan.slices)
        assertTrue(plan.slices!!.partial)
        val bytesBound = planLongImage(1080, ImageLimits.Standard, 20, ImageLimits.base64Bytes(720 * 60 * 10L) * 3, ::count, fakeMeasure(20))
        assertEquals(3, bytesBound.slices?.kept)
        assertEquals(4, bytesBound.slices?.total)
    }

    @Test fun noRoomForEvenOneSliceLeavesItToTheOrdinaryOverLimitHandling() {
        val plan = planLongImage(1080, ImageLimits.Standard, countRoom = 0, byteRoom = 30L shl 20, ::count, fakeMeasure(1))
        assertNull(plan.slices)
        assertEquals(720 * 60 * 10L, plan.minBytes)
        val perImage = planLongImage(1080, ImageLimits(imageBytes = 1000), 20, 30L shl 20, ::count, fakeMeasure(20))
        assertNull("a slice over image_bytes never goes", perImage.slices)
    }

    // --- composer accounting and message ---

    private fun longCandidate(id: String, plan: (Int, Long) -> LongImagePlan?) =
        PhotoCandidate(ComposerAttachment(id, "$id.png", "", image = true, size = 9_000_000), long = LongPhoto(plan))

    private fun photo(id: String, bytes: Long = 100_000) =
        ComposerAttachment(id, "$id.jpg", "", image = true, size = bytes, scaledBytes = bytes, uploadState = DraftUploadState.Uploaded, path = "/tmp/$id.jpg")

    @Config(qualifiers = "en")
    @Test fun aLongCandidateTakesOnePlacePerSliceAfterOrdinaryPhotosAndWarnsWhenCut() {
        val limits = ImageLimits(perMessage = 5)
        var askedRoom = -1
        val plan = planComposerPhotos(listOf(photo("held")), listOf(
            longCandidate("long") { countRoom, _ ->
                askedRoom = countRoom
                LongImagePlan(LongImageSlices(720, 60, countRoom, 6), List(countRoom) { 50_000L })
            },
            PhotoCandidate(photo("new").copy(path = null, uploadState = DraftUploadState.Pending), scaledBytes = 100_000),
        ), limits, canSpill = true)
        assertEquals("ordinary photos are admitted first", 3, askedRoom)
        assertEquals(listOf("long", "new"), plan.acceptedPhotos.map { it.id })
        val long = plan.acceptedPhotos.first()
        assertEquals(LongImageSlices(720, 60, 3, 6), long.slices)
        assertEquals(3, long.pictureCount)
        assertEquals(150_000L, long.scaledBytes)
        assertEquals(0, composerPhotoRoom(listOf(photo("held")) + plan.acceptedPhotos, limits))
        assertEquals(listOf("This image is too long for one message: only the first 3 of 6 parts will be sent."),
            plan.notices(context.resources, limits))
    }

    @Test fun aLongCandidateWithNoRoomSpillsLikeAnyPicture() {
        val limits = ImageLimits(perMessage = 1)
        val plan = planComposerPhotos(listOf(photo("held")), listOf(longCandidate("long") { _, _ -> LongImagePlan(null, emptyList(), 80_000) }),
            limits, canSpill = true)
        assertTrue(plan.acceptedPhotos.isEmpty())
        assertEquals(listOf("long"), plan.spilledFiles.map { it.id })
        assertEquals(1, plan.spilledByCount)
    }

    @Test fun ordinaryPhotosArePlannedExactlyAsBefore() {
        val limits = ImageLimits(perMessage = 3, requestBytes = ImageLimits.BODY_ROOM + 600_000)
        val incoming = List(4) { PhotoCandidate(photo("n$it").copy(path = null), scaledBytes = 150_000L + it) }
        val plan = planComposerPhotos(listOf(photo("held")), incoming, limits, canSpill = true)
        assertEquals(listOf("n0", "n1"), plan.acceptedPhotos.map { it.id })
        assertTrue(plan.acceptedPhotos.all { it.slices == null && it.pictureCount == 1 })
        assertEquals(listOf("n2", "n3"), plan.spilledFiles.map { it.id })
        assertTrue(plan.partialSlices.isEmpty())
    }

    @Test fun aSlicedPhotoSendsItsPathsInOrderWithANote() {
        val state = ChatComposerState()
        state.longImageNote = { attached, total -> if (attached < total) "(cut $attached/$total)" else "(split $attached)" }
        state.photosOnlyText = "Please look at the images"
        state.attachments = listOf(
            photo("a"),
            photo("long").copy(path = "/tmp/long-1.jpg\n/tmp/long-2.jpg\n/tmp/long-3.jpg"),
        )
        val message = state.message()
        assertEquals("Please look at the images\n\n(split 3)\n\n<attached_images>\n/tmp/a.jpg\n/tmp/long-1.jpg\n/tmp/long-2.jpg\n/tmp/long-3.jpg\n</attached_images>", message)
        state.attachments = listOf(photo("long").copy(path = "/tmp/l-1.jpg\n/tmp/l-2.jpg", slices = LongImageSlices(720, 60, 2, 5)))
        state.value = androidx.compose.ui.text.input.TextFieldValue("read this")
        assertEquals("read this\n\n(cut 2/5)\n\n<attached_images>\n/tmp/l-1.jpg\n/tmp/l-2.jpg\n</attached_images>", state.message())
    }

    @Test fun ordinaryPhotosKeepTheirMessageAndStayEditable() {
        val state = ChatComposerState()
        state.longImageNote = { _, _ -> "(note)" }
        state.attachments = listOf(photo("a"))
        assertEquals("<attached_images>\n/tmp/a.jpg\n</attached_images>", state.message())
        val local = photo("a").copy(uri = "content://x/a")
        assertTrue(local.editable)
        assertFalse("a sliced picture is not offered to the editor", local.copy(path = "/a-1.jpg\n/a-2.jpg").editable)
    }

    // --- follow-ups from the #35211 review (#35218) ---

    private val justLong = PictureGeometry(1080, 2300, regions = true)
    private fun countJustLong(step: SliceStep) = pictureSliceRanges(justLong, 1600, step).size

    @Test fun aPlanOfOnePieceIsAnOrdinaryPicture() {
        // 1080 × 2300 is below the tightened gates (#36170), so the gate no longer selects it; the planner below is
        // driven directly to keep covering its one-piece step and the ordinary-picture semantics.
        assertNull("1080 × 2300 stays whole under the new gate", longImageShortSide(1080, 2300, 1600))
        assertEquals("it takes two slices at full width", 2, countJustLong(SliceStep(1080, 75)))
        assertEquals("and one at 720", 1, countJustLong(SliceStep(720, 60)))
        val measure: (SliceStep) -> List<Long> = { step -> List(countJustLong(step)) { step.shortSide * step.quality * 10L } }
        val plan = planLongImage(1080, ImageLimits.Standard, countRoom = 1, byteRoom = 30L shl 20, ::countJustLong, measure)
        assertNull("one piece is not a split", plan.slices)
        assertEquals(LongImageSlices(720, 60, 1, 1), plan.single)
        assertEquals(720 * 60 * 10L, plan.minBytes)

        val composed = planComposerPhotos(emptyList(), listOf(
            PhotoCandidate(ComposerAttachment("long", "long.png", "content://x/long", image = true, size = 9_000_000),
                long = LongPhoto { countRoom, byteRoom -> planLongImage(1080, ImageLimits.Standard, countRoom, byteRoom, ::countJustLong, measure) }),
        ), ImageLimits(perMessage = 1), canSpill = true)
        val picture = composed.acceptedPhotos.single()
        assertEquals("the piece's plan stays, so the upload sends that piece", LongImageSlices(720, 60, 1, 1), picture.slices)
        assertNull("no \"Split into 1\" badge", picture.split)
        assertEquals(1, picture.pictureCount)
        assertEquals(720 * 60 * 10L, picture.size)
        assertEquals("held at the bytes of the piece it uploads", 720 * 60 * 10L, picture.scaledBytes)
        assertTrue("once up, it can be marked up like any photo", picture.copy(path = "/tmp/long.jpg").editable)
        assertTrue(composed.partialSlices.isEmpty())
        assertTrue(composed.notices(context.resources, ImageLimits(perMessage = 1)).isEmpty())
        val state = ChatComposerState().apply {
            longImageNote = { _, _ -> "(split)" }
            attachments = listOf(picture.copy(path = "/tmp/long.jpg", uploadState = DraftUploadState.Uploaded))
        }
        assertEquals("no order note", "<attached_images>\n/tmp/long.jpg\n</attached_images>", state.message())
        assertEquals("it holds one place, at its own bytes", listOf(ImageLimits.base64Bytes(720 * 60 * 10L)),
            heldPictureBase64(picture, ImageLimits.Standard))

        // No room even for the piece: it spills as a file like any picture, with no plan left on it.
        val spilled = planComposerPhotos(listOf(photo("held")), listOf(
            PhotoCandidate(ComposerAttachment("long", "long.png", "content://x/long", image = true, size = 9_000_000),
                long = LongPhoto { countRoom, byteRoom -> planLongImage(1080, ImageLimits.Standard, countRoom, byteRoom, ::countJustLong, measure) }),
        ), ImageLimits(perMessage = 1), canSpill = true)
        assertTrue(spilled.acceptedPhotos.isEmpty())
        assertNull(spilled.spilledFiles.single().slices)
    }

    @Test fun aCarriedOnePiecePlanUploadsThatPieceAsAnOrdinaryPicture() = runTest {
        // The tightened gate (#36170) never lets a fresh plan collapse to one piece, but a carried one-piece plan (a
        // restored draft or a kept piece) still goes up as a single ordinary JPEG through the photo path.
        val uri = pictureUri("just-long.png", 1080, 3000, lines = false)
        val geometry = checkNotNull(pictureGeometry(context, uri))
        val single = LongImageSlices(720, 60, 1, 1)
        var expectedBytes = 0L
        encodeLongImageSlices(context, uri, geometry, 1600, SliceStep(720, 60), limit = 1) { bytes ->
            expectedBytes = bytes.size.toLong()
        }

        val uploads = mutableListOf<String>()
        val sent = mutableListOf<File>()
        val service = object : ChatComposerService {
            override val deliveries = MutableStateFlow(emptyMap<String, ComposerDelivery>())
            override suspend fun upload(session: SessionKey, name: String, file: File): String {
                uploads += name
                sent += File(context.cacheDir, "uploaded-${uploads.size}-$name").also { file.copyTo(it, overwrite = true); created += it }
                return "/up/$name"
            }
            override suspend fun upload(session: SessionKey, name: String, file: File, destination: String): String =
                error("an ordinary photo goes the photo way")
            override suspend fun interrupt(session: SessionKey) = Unit
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) = ComposerDelivery(DeliveryState.Sending)
        }
        val session = SessionKey("machine", "session")
        var sliced: LongImageSlices? = null
        val staged = mutableListOf<Long>()
        // The piece's plan is already on the photo, and the room is gone by the time it goes up (another picture took
        // it, or a restored draft): the very piece that was counted still goes, not a re-encoded whole picture.
        val planned = ComposerAttachment("l", "just-long.png", uri.toString(), image = true, slices = single)
        val path = uploadAttachment(context, service, session, planned, sliceRoom = { 0 to 0L }, onSliced = { sliced = it }) { staged += it }
        assertNull("a carried plan is not handed back again", sliced)
        assertEquals("/up/just-long.jpg", path)
        assertEquals(listOf("just-long.jpg"), uploads)
        assertEquals("the bytes the piece encodes are the bytes staged", listOf(expectedBytes), staged)
        assertEquals("the uploaded file is that piece", expectedBytes, sent.single().length())
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }.also { BitmapFactory.decodeFile(sent.single().path, it) }
        assertEquals("the piece is 720 wide", 720, bounds.outWidth)
        assertTrue("at most max_side long", bounds.outHeight in 1..1600)
    }

    @Test fun anUnplannedTightRoomPlanIsAKeptPartialPrefix() = runTest {
        // An unplanned gated picture planned with room for one slice resolves to the first slice of a multi-piece plan,
        // handed back to be kept (#35266) and uploaded in slice order.
        val uri = pictureUri("tight-long.png", 1080, 3000, lines = false)
        val service = object : ChatComposerService {
            override val deliveries = MutableStateFlow(emptyMap<String, ComposerDelivery>())
            override suspend fun upload(session: SessionKey, name: String, file: File): String =
                error("a slice goes the slice path")
            override suspend fun upload(session: SessionKey, name: String, file: File, destination: String): String =
                "/up/$name"
            override suspend fun interrupt(session: SessionKey) = Unit
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) = ComposerDelivery(DeliveryState.Sending)
        }
        val session = SessionKey("machine", "session")
        var sliced: LongImageSlices? = null
        val attachment = ComposerAttachment("l", "tight-long.png", uri.toString(), image = true)
        val path = uploadAttachment(context, service, session, attachment, sliceRoom = { 1 to (30L shl 20) }, onSliced = { sliced = it }) {}
        assertEquals("/up/tight-long-1.jpg", path)
        assertEquals(LongImageSlices(720, 60, 1, 2), sliced)
        assertTrue("a one-slice prefix of two is still a partial split", sliced!!.partial)
    }

    @Test fun aCarriedOnePiecePlanIsKeptSoARetryStaysWithinBudget() = runTest {
        // A kept one-piece plan (a restored draft, or a piece already planned) survives a failed upload and is reused on
        // retry even after another picture takes the last place (#35266); the tightened gate still admits the geometry.
        val uri = pictureUri("retry-long.png", 1080, 3000, lines = false)
        val geometry = checkNotNull(pictureGeometry(context, uri))
        val single = LongImageSlices(720, 60, 1, 1)
        var expectedBytes = 0L
        encodeLongImageSlices(context, uri, geometry, 1600, SliceStep(720, 60), limit = 1) { bytes ->
            expectedBytes = bytes.size.toLong()
        }
        val limits = ImageLimits(perMessage = 2)

        var failNext = true
        val uploads = mutableListOf<Pair<String, Long>>()
        val service = object : ChatComposerService {
            override val deliveries = MutableStateFlow(emptyMap<String, ComposerDelivery>())
            override suspend fun upload(session: SessionKey, name: String, file: File): String {
                if (failNext) { failNext = false; throw java.io.IOException("connection dropped") }
                uploads += name to file.length(); return "/up/$name"
            }
            override suspend fun upload(session: SessionKey, name: String, file: File, destination: String): String =
                error("an ordinary photo goes the photo way")
            override suspend fun interrupt(session: SessionKey) = Unit
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) = ComposerDelivery(DeliveryState.Sending)
        }
        val session = SessionKey("machine", "session")
        val state = ChatComposerState().apply {
            attachments = listOf(ComposerAttachment("long", "retry-long.png", uri.toString(), image = true,
                uploadState = DraftUploadState.Pending, scaledBytes = expectedBytes, slices = single), photo("held"))
        }
        val first = runCatching { state.uploadDraftAttachment(context, service, session, state.attachments.first(), null, limits) {} }
        assertTrue("the first upload fails", first.isFailure)
        val kept = state.attachments.first { it.id == "long" }
        assertEquals("the kept plan stays with the picture", single, kept.slices)
        assertNull("and it is still an ordinary picture: no badge, note or markup lock", kept.split)
        assertEquals(1, kept.pictureCount)

        // Another picture takes the last place: the carried plan needs no room to re-plan.
        state.attachments = state.attachments + photo("late")
        assertEquals(0, state.sliceRoom("long", limits).first)
        var staged = 0L
        val path = state.uploadDraftAttachment(context, service, session, kept, null, limits) { staged = it }
        assertEquals("/up/retry-long.jpg", path)
        assertEquals("the retry sends the planned piece, at the bytes the piece encodes", listOf("retry-long.jpg" to expectedBytes), uploads)
        assertEquals(expectedBytes, staged)
    }

    @Test fun aRestoredDraftKeepsEachLongPicturesSlicePlan() {
        val partial = photo("partial").copy(path = "/tmp/partial-1.jpg\n/tmp/partial-2.jpg", slices = LongImageSlices(720, 60, 2, 5))
        val pending = ComposerAttachment("pending", "pending.png", "content://x/pending", image = true, size = 9_000_000,
            uploadState = DraftUploadState.Pending, scaledBytes = 1_800_000, slices = LongImageSlices(1080, 75, 6, 6))
        val onePiece = ComposerAttachment("one", "one.png", "content://x/one", image = true, size = 432_000,
            uploadState = DraftUploadState.Pending, scaledBytes = 432_000, slices = LongImageSlices(720, 60, 1, 1))
        val draft = ChatComposerDraft("read these", listOf(partial, pending, photo("plain"), onePiece))
        val stored = JsonCodec.encodeToString(draft.storedAttachments())
        val snapshot = DraftSnapshot(HubScope("hub", "pairing"), DraftKey.Chat(SessionKey("machine", "session")), draft.text, 1,
            JsonCodec.decodeFromString(stored))
        val restored = ChatComposerState(snapshot.composerDraft())
        assertEquals(draft, restored.draft)
        val (backPartial, backPending, backPlain, backOne) = restored.attachments
        assertEquals("a one-piece plan comes back too, for its upload", LongImageSlices(720, 60, 1, 1), backOne.slices)
        assertNull("and it is still an ordinary picture", backOne.split)
        assertEquals(1, backOne.pictureCount)
        assertEquals(LongImageSlices(720, 60, 2, 5), backPartial.slices)
        assertEquals(LongImageSlices(1080, 75, 6, 6), backPending.slices)
        assertNull(backPlain.slices)
        assertEquals("a pending long picture still holds its six places", 6, backPending.pictureCount)
        assertEquals(20 - 2 - 6 - 1 - 1, composerPhotoRoom(restored.attachments, ImageLimits.Standard))
        restored.longImageNote = { attached, total -> if (attached < total) "(cut $attached/$total)" else "(split $attached)" }
        restored.attachments = listOf(backPartial)
        assertEquals("the partial note, not a complete split",
            "read these\n\n(cut 2/5)\n\n<attached_images>\n/tmp/partial-1.jpg\n/tmp/partial-2.jpg\n</attached_images>", restored.message())

        // The composer's own saved state round-trips the same way.
        val saver = ChatComposerState.Saver
        val saved = with(saver) { object : androidx.compose.runtime.saveable.SaverScope { override fun canBeSaved(value: Any) = true }.save(ChatComposerState(draft)) }
        assertEquals(draft.attachments.map { it.slices }, saver.restore(requireNotNull(saved))!!.attachments.map { it.slices })
    }

    @Test fun anOldDraftWithoutSlicesStillReadsAndAPlainPhotoStoresNoSliceKey() {
        val old = """[{"id":"a","type":"Image","uri":"content://x/a","name":"a.png","uploadState":"Uploaded","uploadedPath":"/tmp/a.jpg"}]"""
        val attachments = JsonCodec.decodeFromString<List<DraftAttachment>>(old)
        assertNull(attachments.single().slices)
        val draft = DraftSnapshot(HubScope("hub", "pairing"), DraftKey.Chat(SessionKey("machine", "session")), "", 1, attachments).composerDraft()
        assertNull(draft.attachments.single().slices)
        assertFalse(JsonCodec.encodeToString(draft.storedAttachments()).contains("slices"))
    }

    // --- real pictures ---

    private fun pictureUri(name: String, width: Int, height: Int, lines: Boolean): Uri {
        val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        Canvas(bitmap).apply {
            drawColor(Color.WHITE)
            if (lines) {
                val paint = Paint().apply { color = Color.BLACK; textSize = 36f; isAntiAlias = true }
                var y = 60f
                var row = 1
                while (y < height) { drawText("Line $row: made-up text for slicing", 40f, y, paint); y += 56f; row++ }
            }
        }
        val file = File(File(context.cacheDir, "chat-captures").apply { mkdirs() }, name)
        file.outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        bitmap.recycle()
        created += file
        return FileProvider.getUriForFile(context, "${context.packageName}.chat.files", file)
    }

    @Test fun aMadeUpLongScreenshotBecomesSixFullWidthSlices() {
        val uri = pictureUri("long.png", 1080, 8400, lines = true)
        val long = checkNotNull(longPhoto(context, uri, ImageLimits.Standard)) { "a 1080 × 8400 screenshot is long" }
        val plan = checkNotNull(long.plan(20, 30L shl 20))
        assertEquals(LongImageSlices(1080, 75, 6, 6), plan.slices)
        val sizes = mutableListOf<Pair<Int, Int>>()
        val geometry = pictureGeometry(context, uri)!!
        encodeLongImageSlices(context, uri, geometry, 1600, SliceStep(1080, 75)) { bytes ->
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
            sizes += bounds.outWidth to bounds.outHeight
        }
        assertEquals(List(6) { 1080 to 1600 }, sizes)

        val staged = stageLongImage(context, ComposerAttachment("l", "long.png", uri.toString(), image = true, slices = plan.slices),
            ImageLimits.Standard) { 20 to (30L shl 20) }
        assertNotNull(staged)
        created += staged!!.second
        assertEquals(6, staged.second.size)
        assertTrue(staged.second.all { it.length() > 0 })
    }

    @Test fun aLongPictureUploadsItsSlicesInOrderWhereAPhotoWouldGo() = runTest {
        val uri = pictureUri("tall.png", 1080, 8400, lines = false)
        val uploads = mutableListOf<Pair<String, String>>()
        val service = object : ChatComposerService {
            override val deliveries = MutableStateFlow(emptyMap<String, ComposerDelivery>())
            override suspend fun upload(session: SessionKey, name: String, file: File): String = error("a slice is never a temporary upload")
            override suspend fun upload(session: SessionKey, name: String, file: File, destination: String): String {
                uploads += name to destination; return "/up/$name"
            }
            override suspend fun interrupt(session: SessionKey) = Unit
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) = ComposerDelivery(DeliveryState.Sending)
        }
        val session = SessionKey("machine", "session")
        val photo = ComposerAttachment("t", "tall.png", uri.toString(), image = true)
        var sliced: LongImageSlices? = null
        val paths = uploadAttachment(context, service, session, photo, sliceRoom = { 20 to (30L shl 20) }, onSliced = { sliced = it })
        assertEquals(LongImageSlices(1080, 75, 6, 6), sliced)
        assertEquals(List(6) { "/up/tall-${it + 1}.jpg" }.joinToString("\n"), paths)
        assertEquals(List(6) { "tall-${it + 1}.jpg" to "attachment" }, uploads)
        uploads.clear()
        uploadAttachment(context, service, session, photo, destination = "health", sliceRoom = { 20 to (30L shl 20) })
        assertEquals(List(6) { "health" }, uploads.map { it.second })
    }

    @Test fun anOrdinaryPhotoIsNotALongPicture() {
        val uri = pictureUri("photo.png", 2000, 1500, lines = false)
        assertNull(longPhoto(context, uri, ImageLimits.Standard))
        assertNull(stageLongImage(context, ComposerAttachment("p", "photo.png", uri.toString(), image = true), ImageLimits.Standard) { 20 to (30L shl 20) })
        val strip = pictureUri("strip.png", 600, 1500, lines = false)
        assertNull("a strip within max_side is sent whole", longPhoto(context, strip, ImageLimits.Standard))
    }
}
