plugins {
    id("persona.android.library")
    // Its tests expect CoreText in Simplified Chinese (CoreTextFallback).
    id("persona.coretext.zh")
    id("persona.compose")
    id("persona.hilt")
}

android {
    namespace = "persona.feature.chat"
    buildFeatures { buildConfig = true }
    defaultConfig {
        buildConfigField("boolean", "FOCUS_LAB", (providers.gradleProperty("personaFocusLab").orNull == "true").toString())
    }
    // A message's source line is drawn on the JVM (Robolectric's native graphics) for its screenshots.
    testOptions {
        unitTests {
            isIncludeAndroidResources = true
            all {
                // Robolectric resource/theme tables and Compose state grow across 300+ test classes; recycle the worker
                // every 40 classes under a bounded 1.5 GiB heap (fits 2 parallel CI workers) and fail fast on OOM.
                it.maxHeapSize = "1536m"
                it.forkEvery = 40
                it.jvmArgs("-XX:+ExitOnOutOfMemoryError")
            }
        }
    }
    defaultConfig { testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner" }
}

dependencies {
    implementation(project(":core:contracts"))
    implementation(project(":core:domain"))
    implementation(project(":core:designsystem"))
    implementation(project(":core:chatlist"))
    implementation(project(":core:navigation"))
    implementation(project(":core:moduleapi"))
    implementation(project(":feature:inbox"))
    implementation(project(":feature:files"))
    implementation(libs.androidx.activity)
    implementation(libs.androidx.webkit)
    implementation(libs.compose.ui)
    implementation(libs.compose.material3)
    implementation(libs.androidx.lifecycle.compose)
    implementation(libs.androidx.core)
    implementation(libs.androidx.navigation3.runtime)
    implementation(libs.coroutines.android)
    implementation(libs.serialization.json)
    implementation(libs.markdown)
    implementation(libs.coil.compose)
    testImplementation(libs.junit)
    testImplementation(libs.coroutines.test)
    testImplementation(project(":core:hub"))
    testImplementation(project(":core:data"))
    testImplementation("com.squareup.okhttp3:mockwebserver:${libs.versions.okhttp.get()}")
    testImplementation(platform(libs.compose.bom))
    testImplementation("androidx.compose.ui:ui-test-junit4")
    testImplementation("androidx.compose.ui:ui-test-manifest")
    testImplementation("org.robolectric:robolectric:4.17")
    testImplementation("androidx.test.ext:junit:1.3.0")
    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation("androidx.compose.ui:ui-test-junit4")
    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("androidx.test.ext:junit:1.3.0")
}
