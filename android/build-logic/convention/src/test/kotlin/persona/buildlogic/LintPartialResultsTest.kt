package persona.buildlogic

import java.io.File
import java.nio.file.Files
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class LintPartialResultsTest {
    @Test fun canonicalizerIgnoresNonLintClasspathGracefully() {
        val temp = Files.createTempDirectory("lint-partial-results-test").toFile()
        try {
            val moduleDir = File(temp, "demo").apply { mkdirs() }
            val dataFile = File(moduleDir, "data").apply { writeBytes(byteArrayOf(1, 2, 3, 4)) }
            val fakeJar = File(temp, "empty.jar").apply { writeBytes(byteArrayOf()) }
            // When lint-checks internals are absent (for example an incompatible future Lint jar), fail open without corrupting files.
            ThreadConstraintCanonicalizer.canonicalizeAll(listOf(moduleDir), listOf(fakeJar))
            assertTrue(dataFile.isFile)
            assertEquals(listOf<Byte>(1, 2, 3, 4), dataFile.readBytes().toList())
        } finally {
            temp.deleteRecursively()
        }
    }
}
