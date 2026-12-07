# R8/ProGuard rules (in effect when minify+shrink is enabled for release).
# Goal: keep dio / xterm / local_auth / flutter_secure_storage and the Flutter embedding
# from being stripped or wrongly obfuscated. Rationale per rule; re-review after upgrading deps.

# ---- Flutter embedding (reflection entry points) ----
-keep class io.flutter.app.** { *; }
-keep class io.flutter.plugin.** { *; }
-keep class io.flutter.util.** { *; }
-keep class io.flutter.view.** { *; }
-keep class io.flutter.** { *; }
-keep class io.flutter.plugins.** { *; }
-dontwarn io.flutter.embedding.**

# GeneratedPluginRegistrant invokes plugin registration via reflection
-keep class io.flutter.plugins.GeneratedPluginRegistrant { *; }

# ---- dio (interceptors/adapters via generic reflection) ----
-keep class io.flutter.plugins.** { *; }
-keepclassmembers class * {
    @retrofit2.http.* <methods>;
}
# dio ships its own consumer rules; here we backstop the OkHttp/HttpClient adapters it reflects on
-keep class okhttp3.** { *; }
-keep interface okhttp3.** { *; }
-dontwarn okhttp3.**
-dontwarn retrofit2.**
-keep class org.apache.http.** { *; }
-dontwarn org.apache.http.**

# ---- flutter_secure_storage (MethodChannel + Android Keystore) ----
# Keystore/JCA is instantiated by reflection via algorithm name; impl classes must not be stripped
-keep class android.security.** { *; }
-keep class java.security.** { *; }
-keep class javax.crypto.** { *; }
-dontwarn javax.crypto.**

# ---- local_auth (FragmentActivity + BiometricPrompt reflection callbacks) ----
-keep class androidx.fragment.app.** { *; }
-keep class androidx.biometric.** { *; }
-dontwarn androidx.biometric.**
-keep class io.flutter.plugins.localauth.** { *; }

# ---- xterm (platform view embedding) ----
-keep class xterm.** { *; }
-dontwarn xterm.**

# ---- web_socket_channel / dart:io WebSocket (no special reflection; just prevent stripping interfaces) ----
-keep class java.net.** { *; }
-keep class javax.net.** { *; }
-dontwarn javax.net.**

# ---- General: keep annotations and generic signatures (Gson/dio reflection depends on them) ----
-keepattributes *Annotation*, Signature, InnerClasses, EnclosingMethod
-keepattributes SourceFile, LineNumberTable
-renamesourcefileattribute SourceFile

# Native methods and JNI
-keepclasseswithmembernames class * {
    native <methods>;
}
-keepclassmembers class * {
    @android.webkit.JavascriptInterface <methods>;
}
