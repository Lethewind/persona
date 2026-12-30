import persona.buildlogic.addRobolectricShadows
import persona.buildlogic.configureDeterministicLintPartialResults
import persona.buildlogic.configureFilteredTestRuns
import persona.buildlogic.configureReturnValueChecks

plugins {
    id("com.android.application")
}

// A --tests run draws its screenshots instead of taking a result from the build cache (persona/buildlogic/TestRuns.kt).
configureFilteredTestRuns()
// A dropped must-use result is a compile error (persona/buildlogic/ReturnValues.kt).
configureReturnValueChecks()
// Stabilize ThreadConstraint partial-result binaries so lintAnalyzeDebug outputs are byte-deterministic (#50900).
configureDeterministicLintPartialResults()

val libs = extensions.getByType<VersionCatalogsExtension>().named("libs")
android {
    buildToolsVersion = libs.findVersion("buildTools").get().requiredVersion
    compileSdk = libs.findVersion("compileSdk").get().requiredVersion.toInt()
    defaultConfig {
        minSdk = libs.findVersion("minSdk").get().requiredVersion.toInt()
        targetSdk = libs.findVersion("targetSdk").get().requiredVersion.toInt()
    }
    // The Robolectric shadows every Android module's tests share (persona/buildlogic/RobolectricShadows.kt).
    addRobolectricShadows(sourceSets.getByName("test"))
    // CoreText in Simplified Chinese is opt-in per module: persona.coretext.zh.
    compileOptions {
        sourceCompatibility = JavaVersion.toVersion(libs.findVersion("jvm").get().requiredVersion)
        targetCompatibility = JavaVersion.toVersion(libs.findVersion("jvm").get().requiredVersion)
    }
}
