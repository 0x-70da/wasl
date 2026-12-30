plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "com.wasl.agent"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.wasl.agent"
        minSdk = 26
        targetSdk = 35
        versionCode = 1
        versionName = "0.2.0"
    }

    buildTypes {
        release {
            isMinifyEnabled = false
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions {
        jvmTarget = "17"
    }
    lint {
        abortOnError = true
    }
}

dependencies {
    // Zero AndroidX / third-party runtime dependencies by design:
    // framework NotificationListenerService, SQLite, JobScheduler, Keystore.
    testImplementation("junit:junit:4.13.2")
}
