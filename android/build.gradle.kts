// Pinned toolchain: Gradle 8.9, AGP 8.7.3, Kotlin 2.0.21, JDK 17.
// No Gradle wrapper jar is committed (binary); run `gradle wrapper` once
// locally, or use the pinned Gradle in CI (see .github/workflows/ci.yml).
plugins {
    id("com.android.application") version "8.7.3" apply false
    id("org.jetbrains.kotlin.android") version "2.0.21" apply false
}
