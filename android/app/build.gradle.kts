plugins {
    id("com.android.application")
}

android {
    namespace = "app.wpass"
    compileSdk = 35
    defaultConfig {
        applicationId = "app.wpass"
        minSdk = 26
        targetSdk = 35
        versionCode = 1
        versionName = "0.1.0"
        ndk { abiFilters += "arm64-v8a" } // one ABI: the Go core is most of the APK
    }
    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            signingConfig = signingConfigs.getByName("debug") // sideloaded; use your own key to publish
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}

// No AndroidX, Compose, coroutines or Play services (DESIGN.md §2). Only the Go core.
dependencies {
    implementation(files("libs/wpass.aar"))
}
