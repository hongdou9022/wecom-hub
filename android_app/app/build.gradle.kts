import java.util.Properties

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

val localProps = Properties()
val localPropsFile = rootProject.file("local.properties")
if (localPropsFile.exists()) {
    localPropsFile.inputStream().use { localProps.load(it) }
}

// Server address is injected at build time; never commit a real domain to this public repo.
// Precedence: -PAPP_BASE_URL / ORG_GRADLE_PROJECT_APP_BASE_URL > env APP_BASE_URL > local.properties.
val appBaseUrl = (
    (project.findProperty("APP_BASE_URL") as String?)
        ?: System.getenv("APP_BASE_URL")
        ?: localProps.getProperty("APP_BASE_URL")
        ?: ""
).trim().trimEnd('/')
val escapedBaseUrl = appBaseUrl
    .replace("\\", "\\\\")
    .replace("\"", "\\\"")

android {
    namespace = "com.cloud.xyzs"
    compileSdk = 35

    defaultConfig {
        applicationId = "com.cloud.xyzs"
        minSdk = 24
        targetSdk = 34
        versionCode = 1
        versionName = "1.0.0"
        buildConfigField("String", "APP_BASE_URL", "\"$escapedBaseUrl\"")
    }

    buildTypes {
        release {
            isMinifyEnabled = false
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro"
            )
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    buildFeatures {
        buildConfig = true
    }
}