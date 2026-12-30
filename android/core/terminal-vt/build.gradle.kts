import java.io.File
import java.nio.file.Files
import java.nio.file.StandardCopyOption.ATOMIC_MOVE
import java.nio.file.StandardCopyOption.REPLACE_EXISTING
import javax.inject.Inject
import org.gradle.process.ExecOperations
import org.jetbrains.kotlin.gradle.tasks.KotlinCompile
import persona.buildlogic.NativeHost
import persona.buildlogic.NativeLibraryPath

plugins {
    id("persona.jvm.library")
}

dependencies {
    api(project(":core:terminal"))
    testImplementation(libs.serialization.json)
}

// Like HostCoreLibrary, track sources and toolchain inputs separately from the paths passed to the build command.
abstract class BuildHostTerminalVt @Inject constructor(private val execOperations: ExecOperations) : DefaultTask() {
    @get:Internal abstract val workspace: DirectoryProperty
    @get:Internal abstract val javaHome: DirectoryProperty
    @get:InputFiles @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val sources: ConfigurableFileCollection
    @get:InputFiles @get:PathSensitive(PathSensitivity.RELATIVE)
    abstract val jniHeaders: ConfigurableFileCollection
    @get:Input abstract val host: Property<String>
    @get:Input abstract val compiler: Property<String>
    @get:Input abstract val compilerVersion: Property<String>
    @get:Internal abstract val jobs: Property<String>
    @get:OutputDirectory abstract val outputDirectory: DirectoryProperty

    @TaskAction fun build() {
        val source = workspace.get().asFile
        val staging = temporaryDir.toPath()
        execOperations.exec {
            workingDir = source
            environment("JAVA_HOME", javaHome.get().asFile.absolutePath)
            environment("CC", compiler.get())
            environment("PERSONA_TERMINAL_VT_JOBS", jobs.get())
            commandLine(NativeHost.bash(), source.resolve("scripts/build-host.sh"), staging)
        }
        val output = outputDirectory.get().asFile.toPath()
        Files.createDirectories(output)
        for (name in listOf("libpersona_terminal_vt.a", System.mapLibraryName("persona_terminal_vt"))) {
            // macOS refuses to load a signed library whose bytes changed on the same inode.
            Files.move(staging.resolve(name), output.resolve(name), ATOMIC_MOVE, REPLACE_EXISTING)
        }
    }
}

val nativeWorkspace = rootProject.layout.projectDirectory.dir("../native/terminal-vt")
val hostOs = providers.systemProperty("os.name").get()
val hostArch = providers.systemProperty("os.arch").get()
val macHost = hostOs.startsWith("Mac")
// Prefer explicit CC, then clang, then gcc/cc on Linux hosts (e.g. minimal Linux CI images without clang).
// Windows has no system C compiler to rely on: build-host.sh uses the pinned Zig's `zig cc`, which upstream.json (a
// source above) identifies, and ignores CC.
fun findOnPath(command: String): Boolean {
    val path = System.getenv("PATH") ?: return false
    return path.split(File.pathSeparatorChar).any { dir ->
        dir.isNotEmpty() && File(dir, command).let { it.isFile && it.canExecute() }
    }
}
val hostCompiler = if (NativeHost.isWindows) providers.provider { "zig cc" }
    else providers.environmentVariable("CC").filter { it.isNotEmpty() }.orElse(providers.provider {
        if (macHost) "clang"
        else listOf("clang", "gcc", "cc").firstOrNull(::findOnPath) ?: "clang"
    })
val jdk = javaToolchains.launcherFor { languageVersion.set(JavaLanguageVersion.of(21)) }
val buildHostTerminalVt = tasks.register<BuildHostTerminalVt>("buildHostTerminalVt") {
    description = "Builds the host Terminal VT library for checked JNI tests."
    workspace.set(nativeWorkspace)
    sources.from(fileTree(nativeWorkspace) { include("c/**", "jni/**", "scripts/**", "patches/**", "upstream.json") })
    javaHome.set(jdk.map { it.metadata.installationPath })
    jniHeaders.from(javaHome.map { it.dir("include").asFileTree })
    host.set("$hostOs/$hostArch")
    compiler.set(hostCompiler)
    compilerVersion.set(if (NativeHost.isWindows) providers.provider { "pinned in upstream.json" } else providers.exec {
        if (macHost) commandLine("xcrun", "--sdk", "macosx", "clang", "--version")
        else commandLine(hostCompiler.get(), "--version")
    }.standardOutput.asText)
    jobs.set(providers.environmentVariable("PERSONA_TERMINAL_VT_JOBS").orElse("2"))
    outputDirectory.set(layout.buildDirectory.dir("native/host"))
}

val libraryName = System.mapLibraryName("persona_terminal_vt")
val hostLibrary = buildHostTerminalVt.flatMap { it.outputDirectory.file(libraryName) }
// Only tests consume this artifact. The normal JVM jar contains no host binaries or fixture resources.
val hostTerminalVtElements = configurations.create("hostTerminalVtElements") {
    isCanBeConsumed = true
    isCanBeResolved = false
}
artifacts.add(hostTerminalVtElements.name, hostLibrary)

// Also run the unmodified client fixture suite in the checked-JNI JVM. Input encoding and
// presentation fixtures exercise the same Kotlin code whichever grid engine is selected.
tasks.named<KotlinCompile>("compileTestKotlin") {
    source(rootProject.layout.projectDirectory.file("core/terminal/src/test/kotlin/persona/core/terminal/TerminalFixturesTest.kt"))
}
tasks.processTestResources {
    from(rootProject.layout.projectDirectory.file("../spec/fixtures/terminal/recorded.json")) {
        into("terminal")
    }
}
val herdrCapture = providers.environmentVariable("PERSONA_TERMINAL_VT_HERDR_CAPTURE")
tasks.test {
    jvmArgs("-Xcheck:jni")
    jvmArgumentProviders.add(NativeLibraryPath(files(hostLibrary)))
    herdrCapture.orNull?.let { path ->
        inputs.file(path).withPropertyName("herdrCapture").withPathSensitivity(PathSensitivity.NONE)
        environment("PERSONA_TERMINAL_VT_HERDR_CAPTURE", path)
    }
}
