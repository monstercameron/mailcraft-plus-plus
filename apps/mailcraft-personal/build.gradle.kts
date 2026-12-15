// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
plugins {
    id("com.android.application") version "9.0.1"
    id("org.jetbrains.kotlin.plugin.compose") version "2.3.20"
}
val nativeReader = file("src/main/jniLibs/arm64-v8a/libpersonal_reader.so")
tasks.register("verifyReaderBridge") {
    doLast { check(nativeReader.isFile) { "Build the ARM64 reader library first. See README.md." } }
}
// Package the same version used by Android so the relay can identify a
// mounted APK independently of its own release.
abstract class ReaderVersionAsset : DefaultTask() {
    @get:Input abstract val versionName: Property<String>
    @get:OutputDirectory abstract val directory: DirectoryProperty
    @TaskAction fun write() {
        directory.file("mailcraft-version.txt").get().asFile.writeText(versionName.get())
    }
}
androidComponents.onVariants { variant ->
    val generate = tasks.register<ReaderVersionAsset>("generate${variant.name.replaceFirstChar { it.uppercase() }}ReaderVersion") {
        versionName.set(variant.outputs.single().versionName)
    }
    variant.sources.assets?.addGeneratedSourceDirectory(generate, ReaderVersionAsset::directory)
}
tasks.matching { it.name == "preBuild" }.configureEach { dependsOn("verifyReaderBridge") }
android {
    namespace = "work.mailcraft.personal"
    compileSdk { version = release(37) { minorApiLevel = 0 } }
    defaultConfig {
        applicationId = "work.mailcraft.personal"
        minSdk = 33
        targetSdk = 37
        val semver = file("../../VERSION").readText().trim()
        val (major, minor, patch) = semver.split('.').map(String::toInt)
        require(major in 0..2099 && minor in 0..999 && patch in 0..999)
        versionCode = major * 1_000_000 + minor * 1_000 + patch
        versionName = semver
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        ndk { abiFilters += "arm64-v8a" }
    }
    buildTypes {
        debug {
            applicationIdSuffix = ".qa"
            buildConfigField("String","ORIGIN","\"https://localhost:18443\"")
        }
        release {
            val origin = providers.gradleProperty("readerOrigin").orElse("https://mail.example.org").get()
            require(Regex("https://[a-z0-9.-]+(:[0-9]{1,5})?").matches(origin))
            buildConfigField("String","ORIGIN","\"$origin\"")
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures { compose = true; buildConfig = true }
}
kotlin { jvmToolchain(21) }
dependencies {
    implementation(platform("androidx.compose:compose-bom:2026.03.01"))
    implementation("androidx.activity:activity-compose:1.13.0")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.foundation:foundation")
    implementation("androidx.compose.animation:animation")
    implementation("com.squareup.okhttp3:okhttp:5.5.1")
    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("androidx.test.ext:junit:1.3.0")
    androidTestImplementation("androidx.test.uiautomator:uiautomator:2.3.0")
}
